package diagnostic

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"time"
)

// Each bound is inclusive. The final bucket captures everything above 5 seconds.
var latencyBounds = [...]int{1, 2, 4, 8, 12, 16, 20, 25, 32, 40, 50, 64, 80, 100, 125, 160, 200, 250, 320, 400, 500, 640, 800, 1000, 1500, 2000, 3000, 5000}

func Bucket(capture *Capture, profile string, events io.Reader) (*Latency, error) {
	if err := validateCapture(capture); err != nil {
		return nil, err
	}
	if profile == "" {
		return nil, errors.New("a workload profile is required")
	}
	out := &Latency{Version: Version, Workload: capture.Workload, Profile: profile}
	for i := 1; i < len(capture.Samples); i++ {
		a, b := capture.Samples[i-1], capture.Samples[i]
		if !clocksAgree(a, b) {
			return nil, fmt.Errorf("wall and monotonic clocks disagree near sample %d; collect again before joining request times", i)
		}
		out.Windows = append(out.Windows, Traffic{Start: a.At, End: b.At, Buckets: make([]uint64, len(latencyBounds)+1)})
	}
	windowAt := func(at time.Time) *Traffic {
		// The windows are left-inclusive and right-exclusive.
		i := sort.Search(len(out.Windows), func(i int) bool { return out.Windows[i].End.After(at) })
		if i == len(out.Windows) || at.Before(out.Windows[i].Start) {
			return nil
		}
		return &out.Windows[i]
	}

	scanner := bufio.NewScanner(events)
	for line := 1; scanner.Scan(); line++ {
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var request struct {
			Offered   time.Time `json:"offered_at"`
			Completed time.Time `json:"completed_at"`
			OK        *bool     `json:"ok"`
		}
		if err := Decode(bytes.NewReader(scanner.Bytes()), &request); err != nil {
			return nil, fmt.Errorf("request line %d: %w", line, err)
		}
		if request.Offered.IsZero() || request.Completed.IsZero() || request.Completed.Before(request.Offered) || request.OK == nil {
			return nil, fmt.Errorf("request line %d: require offered_at, completed_at at or after offered_at, and ok", line)
		}
		if window := windowAt(request.Offered); window != nil {
			window.Offered++
		}
		window := windowAt(request.Completed)
		if window == nil {
			continue
		}
		if !*request.OK {
			window.Failed++
			continue
		}
		window.Successful++
		duration := request.Completed.Sub(request.Offered)
		bucket := sort.Search(len(latencyBounds), func(i int) bool { return duration <= time.Duration(latencyBounds[i])*time.Millisecond })
		window.Buckets[bucket]++
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read request events: %w", err)
	}
	return out, nil
}

func validateLatency(capture *Capture, latency *Latency) error {
	if latency.Version != Version || latency.Workload != capture.Workload || latency.Profile == "" ||
		len(latency.Windows) != len(capture.Samples)-1 {
		return errors.New("latency version, workload, profile or coverage does not match the capture")
	}
	for i, window := range latency.Windows {
		a, b := capture.Samples[i], capture.Samples[i+1]
		if !window.Start.Equal(a.At) || !window.End.Equal(b.At) || !clocksAgree(a, b) {
			return fmt.Errorf("latency window %d does not align with the capture clock", i+1)
		}
		if len(window.Buckets) != len(latencyBounds)+1 {
			return fmt.Errorf("latency window %d has the wrong bucket count", i+1)
		}
		var sum uint64
		for _, count := range window.Buckets {
			if count > math.MaxUint64-sum {
				return fmt.Errorf("latency window %d overflows", i+1)
			}
			sum += count
		}
		if sum != window.Successful || window.Successful > math.MaxUint64-window.Failed {
			return fmt.Errorf("latency window %d has inconsistent request counts", i+1)
		}
	}
	return nil
}

func p99(counts []uint64, count uint64) *Tail {
	if count == 0 {
		return nil
	}
	rank := count - count/100
	lower := 0
	for i, bound := range latencyBounds {
		if rank <= counts[i] {
			return &Tail{LowerMS: lower, UpperMS: &bound}
		}
		rank -= counts[i]
		lower = bound
	}
	return &Tail{LowerMS: lower}
}

func Decode(input io.Reader, result any) error {
	decoder := json.NewDecoder(input)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(result); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("unexpected JSON value after document")
	}
	return nil
}

func clocksAgree(a, b Sample) bool {
	wall, mono := b.At.Sub(a.At), b.Elapsed-a.Elapsed
	if wall <= 0 || mono <= 0 {
		return false
	}
	tolerance := max(10*time.Millisecond, mono/50)
	return wall >= mono-tolerance && wall <= mono+tolerance
}
