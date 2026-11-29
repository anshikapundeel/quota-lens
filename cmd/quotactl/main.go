package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"quota-lens/internal/diagnostic"
)

const usage = `Quota Lens investigates CPU throttling for one Linux cgroup v2 workload.

Usage
  quotactl capture --workload ID --cgroup PATH --out CPU.json [--host-hierarchy]
  quotactl bucket --capture CPU.json --requests events.ndjson --profile ID --out traffic.json
  quotactl report --capture CPU.json [--latency traffic.json] [--format text|json] [--details]
  quotactl compare --before CPU.json --before-latency traffic.json --after CPU.json --after-latency traffic.json

Use quotactl COMMAND --help for command options.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "quotactl:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(out, usage)
		return nil
	}

	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(errOut)
	parse := func() error {
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return errors.New("unexpected positional arguments")
		}
		return nil
	}
	var err error
	switch args[0] {
	case "capture":
		err = capture(ctx, flags, parse, errOut)
	case "bucket":
		err = bucket(flags, parse)
	case "report":
		err = report(flags, parse, out)
	case "compare":
		err = compare(flags, parse, out)
	default:
		err = fmt.Errorf("unknown command %q; see quotactl --help", args[0])
	}
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

func capture(ctx context.Context, flags *flag.FlagSet, parse func() error, errOut io.Writer) error {
	var opt diagnostic.CaptureOptions
	flags.StringVar(&opt.Workload, "workload", "", "stable workload identifier")
	flags.StringVar(&opt.Root, "cgroup-root", "/sys/fs/cgroup", "visible cgroup v2 root")
	flags.StringVar(&opt.Group, "cgroup", "", "target cgroup directory")
	flags.StringVar(&opt.NodePSI, "node-psi", "/proc/pressure/cpu", "node CPU PSI file")
	flags.DurationVar(&opt.Interval, "interval", time.Second, "sampling interval (minimum 100ms)")
	flags.DurationVar(&opt.Duration, "duration", 30*time.Second, "capture duration (maximum 10m)")
	flags.BoolVar(&opt.HostHierarchy, "host-hierarchy", false, "assert that the supplied root is the host cgroup v2 root")
	destination := flags.String("out", "", "new capture JSON file")
	if err := parse(); err != nil {
		return err
	}
	if opt.Group == "" || *destination == "" {
		return errors.New("capture requires --cgroup and --out")
	}
	if err := requireNew(*destination); err != nil {
		return err
	}
	result, err := diagnostic.Collect(ctx, opt)
	if err != nil {
		if !errors.Is(err, context.Canceled) || result == nil || len(result.Samples) < 2 {
			return err
		}
		fmt.Fprintln(errOut, "quotactl: interrupted; saving complete samples collected so far")
	}
	return writeNew(*destination, result)
}

func bucket(flags *flag.FlagSet, parse func() error) error {
	capturePath := flags.String("capture", "", "capture JSON")
	requestPath := flags.String("requests", "", "one JSON line per offered request")
	profile := flags.String("profile", "", "identity of request mix and arrival pattern")
	destination := flags.String("out", "", "new bucketed latency JSON file")
	if err := parse(); err != nil {
		return err
	}
	if *requestPath == "" || *destination == "" || *profile == "" {
		return errors.New("bucket requires --requests, --profile and --out")
	}
	if err := requireNew(*destination); err != nil {
		return err
	}
	input, err := readJSON[diagnostic.Capture](*capturePath)
	if err != nil {
		return err
	}
	requests, err := os.Open(*requestPath)
	if err != nil {
		return err
	}
	defer requests.Close()
	result, err := diagnostic.Bucket(input, *profile, requests)
	if err != nil {
		return err
	}
	return writeNew(*destination, result)
}

func report(flags *flag.FlagSet, parse func() error, out io.Writer) error {
	capturePath := flags.String("capture", "", "capture JSON")
	latencyPath := flags.String("latency", "", "bucketed latency JSON")
	details := flags.Bool("details", false, "show all sampling windows")
	format := flags.String("format", "text", "output format: text or json")
	opt := analysisFlags(flags)
	if err := parse(); err != nil {
		return err
	}
	var latency *diagnostic.Latency
	if *latencyPath != "" {
		var err error
		latency, err = readJSON[diagnostic.Latency](*latencyPath)
		if err != nil {
			return err
		}
	}
	input, err := readJSON[diagnostic.Capture](*capturePath)
	if err != nil {
		return err
	}
	result, err := diagnostic.Analyze(input, latency, *opt)
	if err != nil {
		return err
	}
	switch *format {
	case "text":
		return printReport(out, result, *details)
	case "json":
		return writeJSON(out, result)
	default:
		return errors.New("format must be text or json")
	}
}

func compare(flags *flag.FlagSet, parse func() error, out io.Writer) error {
	before := flags.String("before", "", "baseline capture JSON")
	after := flags.String("after", "", "candidate capture JSON")
	beforeLatency := flags.String("before-latency", "", "baseline bucketed latency JSON")
	afterLatency := flags.String("after-latency", "", "candidate bucketed latency JSON")
	format := flags.String("format", "text", "output format: text or json")
	opt := analysisFlags(flags)
	if err := parse(); err != nil {
		return err
	}
	a, err := readJSON[diagnostic.Capture](*before)
	if err != nil {
		return err
	}
	b, err := readJSON[diagnostic.Capture](*after)
	if err != nil {
		return err
	}
	x, err := readJSON[diagnostic.Latency](*beforeLatency)
	if err != nil {
		return err
	}
	y, err := readJSON[diagnostic.Latency](*afterLatency)
	if err != nil {
		return err
	}
	result, err := diagnostic.Compare(a, x, b, y, *opt)
	if err != nil {
		return err
	}
	switch *format {
	case "text":
		return printComparison(out, result)
	case "json":
		return writeJSON(out, result)
	default:
		return errors.New("format must be text or json")
	}
}

func analysisFlags(flags *flag.FlagSet) *diagnostic.AnalysisOptions {
	opt := new(diagnostic.AnalysisOptions)
	flags.IntVar(&opt.SLOMS, "slo-ms", 100, "p99 latency objective in milliseconds")
	flags.Uint64Var(&opt.MinRequests, "min-requests", 100, "minimum successes needed for a p99 (at least 100)")
	flags.Float64Var(&opt.PSIPct, "pressure-percent", 5, "CPU PSI some-time threshold per interval")
	return opt
}

func readJSON[T any](path string) (*T, error) {
	if path == "" {
		return nil, errors.New("provide the required input file; see command --help")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	const maxSize = 64 << 20
	if !info.Mode().IsRegular() || info.Size() > maxSize {
		return nil, fmt.Errorf("%s must be a regular JSON file of at most 64 MiB", path)
	}
	limit := &io.LimitedReader{R: file, N: maxSize + 1}
	var value T
	if err := diagnostic.Decode(limit, &value); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if limit.N == 0 {
		return nil, fmt.Errorf("%s exceeds 64 MiB", path)
	}
	return &value, nil
}

func writeJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func requireNew(path string) error {
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("output %q already exists; choose a new file", path)
	}
	return nil
}

func writeNew(path string, value any) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".quotactl-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := writeJSON(file, value); err != nil {
		file.Close()
		return err
	}
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(syncErr, closeErr); err != nil {
		return err
	}
	// Publish the complete file atomically and fail if another writer won the name.
	return os.Link(file.Name(), path)
}
