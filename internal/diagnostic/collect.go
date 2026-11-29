package diagnostic

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type CaptureOptions struct {
	Workload      string
	Root          string
	Group         string
	NodePSI       string
	Interval      time.Duration
	Duration      time.Duration
	HostHierarchy bool
}

type reader struct {
	path       string
	identity   os.FileInfo
	generation uint64
}

func Collect(ctx context.Context, opt CaptureOptions) (*Capture, error) {
	if opt.Workload == "" || opt.Interval < 100*time.Millisecond || opt.Duration < opt.Interval || opt.Duration > 10*time.Minute {
		return nil, errors.New("require a workload, interval of at least 100ms, and duration between one interval and 10m")
	}
	root, err := filepath.EvalSymlinks(opt.Root)
	if err != nil {
		return nil, fmt.Errorf("resolve cgroup root: %w", err)
	}
	group, err := filepath.EvalSymlinks(opt.Group)
	if err != nil {
		return nil, fmt.Errorf("resolve target cgroup: %w", err)
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	group, err = filepath.Abs(group)
	if err != nil {
		return nil, err
	}
	if err := verifyCgroup2(root); err != nil {
		return nil, err
	}
	paths, labels, err := hierarchy(root, group)
	if err != nil {
		return nil, err
	}
	if (int(opt.Duration/opt.Interval)+2)*len(paths) > 30_000 {
		return nil, errors.New("capture exceeds 30,000 scope readings; increase interval or decrease duration")
	}
	if _, err := readCPU(filepath.Join(group, "cpu.stat")); err != nil {
		return nil, fmt.Errorf("initial target cpu.stat: %w", err)
	}

	capture := &Capture{Version: Version, Workload: opt.Workload, Interval: opt.Interval, HostHierarchy: opt.HostHierarchy, Scopes: labels}
	readers := make([]reader, len(paths))
	for i, p := range paths {
		readers[i].path = p
	}

	start := time.Now()
	for slot := time.Duration(0); slot <= opt.Duration; {
		timer := time.NewTimer(max(0, time.Until(start.Add(slot))))
		select {
		case <-ctx.Done():
			timer.Stop()
			return capture, ctx.Err()
		case <-timer.C:
		}

		sampleStart := time.Now()
		sample := Sample{Scopes: make([]Reading, len(readers))}
		for i := range readers {
			sample.Scopes[i] = readers[i].sample()
		}
		node, err := readPSI(opt.NodePSI)
		if err != nil {
			sample.NodeIssue = describe("node cpu pressure", err)
		} else {
			sample.NodePSI = &node
		}
		observed := time.Now()
		sample.ReadTime = observed.Sub(sampleStart)
		midpoint := sampleStart.Add(sample.ReadTime / 2)
		sample.At = midpoint.UTC()
		sample.Elapsed = midpoint.Sub(start)
		capture.Samples = append(capture.Samples, sample)
		if slot == opt.Duration {
			break
		}
		// Skip missed deadlines so an overloaded observer cannot build a backlog.
		slot = min(opt.Duration, (observed.Sub(start)/opt.Interval+1)*opt.Interval)
	}
	return capture, nil
}

func hierarchy(root, leaf string) ([]string, []string, error) {
	rel, err := filepath.Rel(root, leaf)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, nil, errors.New("target must be inside the cgroup root")
	}
	var paths, labels []string
	for current := leaf; ; current = filepath.Dir(current) {
		relative, err := filepath.Rel(root, current)
		if err != nil {
			return nil, nil, err
		}
		label := "/"
		if relative != "." {
			label += filepath.ToSlash(relative)
		}
		paths = append(paths, current)
		labels = append(labels, label)
		if current == root {
			return paths, labels, nil
		}
		if len(paths) == 64 {
			return nil, nil, errors.New("cgroup hierarchy exceeds 64 levels")
		}
	}
}

func (r *reader) sample() Reading {
	var out Reading
	before, err := os.Stat(r.path)
	if err != nil {
		out.Issues = []string{describe("cgroup directory", err)}
		r.identity = nil
		return out
	}
	if r.identity == nil || !os.SameFile(r.identity, before) {
		r.generation++
		r.identity = before
	}
	out.Generation = r.generation
	addIssue := func(source string, err error) {
		out.Issues = append(out.Issues, describe(source, err))
	}
	out.CPU, err = readCPU(filepath.Join(r.path, "cpu.stat"))
	if err != nil {
		addIssue("cpu.stat", err)
	}
	quota, err := readQuota(filepath.Join(r.path, "cpu.max"))
	if err == nil {
		out.Quota = quota
	} else if !errors.Is(err, os.ErrNotExist) {
		addIssue("cpu.max", err)
	}
	psi, err := readPSI(filepath.Join(r.path, "cpu.pressure"))
	if err == nil {
		out.PSI = &psi
	} else {
		addIssue("cpu.pressure", err)
	}
	local, err := readUintFields(filepath.Join(r.path, "cpu.stat.local"))
	if err == nil {
		if value, ok := local["throttled_usec"]; ok {
			out.Local = &value
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		addIssue("cpu.stat.local", err)
	}
	after, err := os.Stat(r.path)
	if err != nil || !os.SameFile(before, after) {
		r.identity = nil
		return Reading{Issues: []string{"cgroup disappeared or changed while sampling"}}
	}
	return out
}

func readCPU(path string) (*CPU, error) {
	values, err := readUintFields(path)
	if err != nil {
		return nil, err
	}
	usage, ok := values["usage_usec"]
	if !ok {
		return nil, errors.New("missing usage_usec")
	}
	cpu := &CPU{Usage: usage}
	periods, hasPeriods := values["nr_periods"]
	throttled, hasThrottled := values["nr_throttled"]
	throttledTime, hasTime := values["throttled_usec"]
	if hasPeriods && hasThrottled && hasTime {
		cpu.Band = &Bandwidth{Periods: periods, Throttled: throttled, Time: throttledTime}
	} else if hasPeriods || hasThrottled || hasTime {
		return nil, errors.New("partial bandwidth counters")
	}
	return cpu, nil
}

func readUintFields(path string) (map[string]uint64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := make(map[string]uint64)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 {
			return nil, errors.New("invalid counter line")
		}
		number, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid %s value", fields[0])
		}
		if _, exists := out[fields[0]]; exists {
			return nil, fmt.Errorf("duplicate %s", fields[0])
		}
		out[fields[0]] = number
	}
	return out, nil
}

func readPSI(path string) (uint64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "some" {
			continue
		}
		for _, field := range fields[1:] {
			if value, ok := strings.CutPrefix(field, "total="); ok {
				return strconv.ParseUint(value, 10, 64)
			}
		}
	}
	return 0, errors.New("missing some total")
}

func readQuota(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(data))
	if len(fields) != 2 {
		return "", errors.New("invalid quota and period")
	}
	for i, field := range fields {
		if i == 0 && field == "max" {
			continue
		}
		number, err := strconv.ParseUint(field, 10, 64)
		if err != nil || number == 0 {
			return "", errors.New("invalid quota or period")
		}
	}
	return strings.Join(fields, " "), nil
}

func describe(source string, err error) string {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	return source + ": " + err.Error()
}
