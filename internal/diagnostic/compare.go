package diagnostic

import (
	"errors"
	"math"
	"slices"
)

type Comparison struct {
	Version    int        `json:"version"`
	Workload   string     `json:"workload"`
	Profile    string     `json:"profile"`
	Comparable bool       `json:"comparable"`
	TailChange string     `json:"tail_change"`
	Issues     []string   `json:"issues,omitempty"`
	Before     RunSummary `json:"before"`
	After      RunSummary `json:"after"`
}

type RunSummary struct {
	Seconds          float64        `json:"seconds"`
	Offered          uint64         `json:"offered"`
	Successful       uint64         `json:"successful"`
	Failed           uint64         `json:"failed"`
	OfferedPerSecond float64        `json:"offered_per_second"`
	GoodputPerSecond float64        `json:"successes_per_second"`
	ErrorPercent     float64        `json:"error_percent"`
	P99              *Tail          `json:"p99,omitempty"`
	TargetQuotas     []string       `json:"observed_target_cpu_max,omitempty"`
	Windows          map[string]int `json:"mechanism_windows"`
}

func Compare(before *Capture, beforeLatency *Latency, after *Capture, afterLatency *Latency, opt AnalysisOptions) (*Comparison, error) {
	if before.Workload != after.Workload || beforeLatency.Profile != afterLatency.Profile {
		return nil, errors.New("captures must declare the same workload and latency profile")
	}
	x, err := Analyze(before, beforeLatency, opt)
	if err != nil {
		return nil, err
	}
	y, err := Analyze(after, afterLatency, opt)
	if err != nil {
		return nil, err
	}
	old, err := summarize(before, x, opt.MinRequests)
	if err != nil {
		return nil, err
	}
	newRun, err := summarize(after, y, opt.MinRequests)
	if err != nil {
		return nil, err
	}
	comparison := &Comparison{Version: Version, Workload: before.Workload, Profile: beforeLatency.Profile, Before: old, After: newRun}
	if old.Offered == 0 || newRun.Offered == 0 || relativeDifference(old.OfferedPerSecond, newRun.OfferedPerSecond) > 0.10 {
		comparison.Issues = append(comparison.Issues, "offered load differs by more than 10% or was unobserved")
	}
	if relativeDifference(old.Seconds, newRun.Seconds) > 0.10 {
		comparison.Issues = append(comparison.Issues, "capture durations differ by more than 10%")
	}
	if old.P99 == nil || newRun.P99 == nil {
		comparison.Issues = append(comparison.Issues, "too few successes for a run-level p99")
	}
	if old.Windows[Insufficient] > 0 || newRun.Windows[Insufficient] > 0 {
		comparison.Issues = append(comparison.Issues, "one or more kernel sampling intervals were insufficient")
	}
	if newRun.ErrorPercent-old.ErrorPercent > 1 || newRun.GoodputPerSecond < 0.90*old.GoodputPerSecond {
		comparison.Issues = append(comparison.Issues, "candidate error share rose by over 1 percentage point or success throughput fell by over 10%")
	}
	comparison.Comparable = len(comparison.Issues) == 0
	comparison.TailChange = "unresolved"
	if comparison.Comparable {
		switch {
		case newRun.P99.UpperMS != nil && *newRun.P99.UpperMS <= old.P99.LowerMS:
			comparison.TailChange = "lower_bucket"
		case old.P99.UpperMS != nil && *old.P99.UpperMS <= newRun.P99.LowerMS:
			comparison.TailChange = "higher_bucket"
		default:
			comparison.TailChange = "overlapping_or_equal_buckets"
		}
	}
	return comparison, nil
}

func relativeDifference(a, b float64) float64 {
	if a == 0 {
		return math.Inf(1)
	}
	return math.Abs(b-a) / a
}

func summarize(capture *Capture, report *Report, minRequests uint64) (RunSummary, error) {
	buckets := make([]uint64, len(latencyBounds)+1)
	s := RunSummary{Windows: make(map[string]int)}
	s.Seconds = (capture.Samples[len(capture.Samples)-1].Elapsed - capture.Samples[0].Elapsed).Seconds()
	for _, window := range report.Windows {
		s.Windows[window.Mechanism]++
		traffic := window.Traffic
		if traffic.Successful > math.MaxUint64-s.Successful || traffic.Failed > math.MaxUint64-s.Failed ||
			traffic.Offered > math.MaxUint64-s.Offered {
			return RunSummary{}, errors.New("run request counts overflow")
		}
		s.Offered += traffic.Offered
		s.Successful += traffic.Successful
		s.Failed += traffic.Failed
		for i, count := range traffic.Buckets {
			buckets[i] += count // Bounded by the validated cumulative successful count.
		}
		if len(window.Evidence) > 0 {
			quota := window.Evidence[0].Quota
			if quota != "" && !slices.Contains(s.TargetQuotas, quota) {
				s.TargetQuotas = append(s.TargetQuotas, quota)
			}
		}
	}
	s.OfferedPerSecond = float64(s.Offered) / s.Seconds
	s.GoodputPerSecond = float64(s.Successful) / s.Seconds
	completions := float64(s.Successful) + float64(s.Failed)
	if completions > 0 {
		s.ErrorPercent = 100 * float64(s.Failed) / completions
	}
	if s.Successful >= minRequests {
		s.P99 = p99(buckets, s.Successful)
	}
	return s, nil
}
