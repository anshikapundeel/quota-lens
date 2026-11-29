package diagnostic

import (
	"errors"
	"fmt"
	"math"
	"path"
	"strings"
	"time"
)

const (
	Insufficient = "insufficient_capture"
	NoSignal     = "no_supported_cpu_signal"
	VisibleOnly  = "incomplete_quota_visibility"
	TargetQuota  = "target_quota_throttling"
	AncestorOnly = "ancestor_quota_throttling"
	Inherited    = "inherited_throttling_supported"
	RunqueueOnly = "runqueue_throttling_source_unknown"
	Pressure     = "cpu_pressure_observed"
	Contention   = "consistent_with_cpu_contention"
)

type AnalysisOptions struct {
	SLOMS       int
	MinRequests uint64
	PSIPct      float64
}

func Analyze(capture *Capture, latency *Latency, options AnalysisOptions) (*Report, error) {
	if err := validateCapture(capture); err != nil {
		return nil, err
	}
	if options.SLOMS < 1 || options.MinRequests < 100 || math.IsNaN(options.PSIPct) || options.PSIPct <= 0 || options.PSIPct > 100 {
		return nil, errors.New("require a positive SLO, at least 100 successes per p99, and a pressure threshold in (0, 100]")
	}
	if latency != nil {
		if err := validateLatency(capture, latency); err != nil {
			return nil, err
		}
	}
	report := &Report{Version: Version, Workload: capture.Workload, HostHierarchy: capture.HostHierarchy,
		SLOMS: options.SLOMS, MinRequests: options.MinRequests, PSIPct: options.PSIPct}
	for i := 1; i < len(capture.Samples); i++ {
		a, b := capture.Samples[i-1], capture.Samples[i]
		window := inspect(capture, a, b, options.PSIPct)
		if latency != nil {
			window.Traffic = &latency.Windows[i-1]
			switch {
			case window.Traffic.Successful < options.MinRequests:
				window.Latency = "too_few_successes"
			default:
				window.P99 = p99(window.Traffic.Buckets, window.Traffic.Successful)
				switch {
				case window.P99.UpperMS != nil && *window.P99.UpperMS <= options.SLOMS:
					window.Latency = "within_slo"
				case window.P99.LowerMS >= options.SLOMS:
					window.Latency = "above_slo"
				default:
					window.Latency = "unresolved_at_bucket_resolution"
				}
			}
		}
		report.Windows = append(report.Windows, window)
	}
	return report, nil
}

func validateCapture(capture *Capture) error {
	if capture.Version != Version || capture.Workload == "" || capture.Interval < 100*time.Millisecond ||
		capture.Interval > 10*time.Minute || len(capture.Scopes) == 0 || len(capture.Scopes) > 64 ||
		len(capture.Samples) < 2 || len(capture.Samples) > 6_002 || len(capture.Scopes)*len(capture.Samples) > 30_000 {
		return errors.New("invalid capture version, workload, interval, hierarchy, or sample count")
	}
	for i, scope := range capture.Scopes {
		if !strings.HasPrefix(scope, "/") || path.Clean(scope) != scope ||
			(i > 0 && (capture.Scopes[i-1] == "/" || path.Dir(capture.Scopes[i-1]) != scope)) {
			return errors.New("capture scopes are not a contiguous leaf-first hierarchy")
		}
	}
	if capture.Scopes[len(capture.Scopes)-1] != "/" {
		return errors.New("capture hierarchy is missing its visible root")
	}
	for i, sample := range capture.Samples {
		if sample.At.IsZero() || sample.Elapsed < 0 || sample.Elapsed > 11*time.Minute ||
			sample.ReadTime < 0 || len(sample.Scopes) != len(capture.Scopes) ||
			(i > 0 && sample.Elapsed <= capture.Samples[i-1].Elapsed) {
			return fmt.Errorf("invalid sample %d scope count or timestamp", i+1)
		}
	}
	return nil
}

func inspect(capture *Capture, a, b Sample, pressureThreshold float64) Window {
	w := Window{Start: a.At, End: b.At, Mechanism: Insufficient, Latency: "not_supplied"}
	duration := b.Elapsed - a.Elapsed
	if duration > 2*capture.Interval || max(a.ReadTime, b.ReadTime) > duration/5 {
		w.Issues = append(w.Issues, "sample gap or read time is too large for interval attribution")
		return w
	}
	if !clocksAgree(a, b) {
		w.Issues = append(w.Issues, "wall clock drifted; external latency cannot be aligned")
	}
	w.NodePSIPct = pressureDelta(a.NodePSI, b.NodePSI, duration)
	if w.NodePSIPct == nil {
		w.Issues = append(w.Issues, "node CPU pressure delta unavailable")
		for _, issue := range []string{a.NodeIssue, b.NodeIssue} {
			if issue != "" {
				w.Issues = append(w.Issues, issue)
			}
		}
	}
	hasTargetQuota, hasAncestorQuota := false, false
	visibleQuota := capture.HostHierarchy
	for i, scope := range capture.Scopes {
		e := inspectScope(scope, a.Scopes[i], b.Scopes[i], duration)
		w.Evidence = append(w.Evidence, e)
		// The actual hierarchy root does not have a bandwidth limit.
		if scope != "/" && (e.Bandwidth == nil || e.Quota == "") {
			visibleQuota = false
		}
		if e.Bandwidth != nil && (e.Bandwidth.Throttled > 0 || e.Bandwidth.Time > 0) {
			if i == 0 {
				hasTargetQuota = true
			} else {
				hasAncestorQuota = true
			}
		}
	}

	leaf := w.Evidence[0]
	leafDelayed := leaf.LocalDelayUS != nil && *leaf.LocalDelayUS > 0
	leafPressure := leaf.PressurePct != nil && *leaf.PressurePct >= pressureThreshold
	nodePressure := w.NodePSIPct != nil && *w.NodePSIPct >= pressureThreshold
	if !visibleQuota {
		w.Issues = append(w.Issues, "effective quota hierarchy is only partially observed")
	}
	if leaf.UsageUS == nil {
		w.Issues = append(w.Issues, "target CPU usage delta unavailable")
		return w
	}
	switch {
	case hasTargetQuota:
		w.Mechanism = TargetQuota
	case hasAncestorQuota && leafDelayed && leaf.Bandwidth != nil:
		w.Mechanism = Inherited
	case hasAncestorQuota:
		w.Mechanism = AncestorOnly
	case leafDelayed:
		w.Mechanism = RunqueueOnly
	case visibleQuota && leafPressure && nodePressure:
		w.Mechanism = Contention
	case leafPressure:
		w.Mechanism = Pressure
	case !visibleQuota:
		w.Mechanism = VisibleOnly
	case leaf.PressurePct == nil || w.NodePSIPct == nil:
		w.Issues = append(w.Issues, "CPU pressure signals are incomplete")
	default:
		w.Mechanism = NoSignal
	}
	return w
}

func inspectScope(scope string, a, b Reading, duration time.Duration) ScopeEvidence {
	e := ScopeEvidence{Scope: scope, Issues: append(append([]string{}, a.Issues...), b.Issues...)}
	if a.Generation == 0 || a.Generation != b.Generation {
		e.Issues = append(e.Issues, "cgroup identity changed or was unavailable")
		return e
	}
	if a.CPU == nil || b.CPU == nil || a.CPU.Usage > b.CPU.Usage {
		e.Issues = append(e.Issues, "cpu.stat missing or usage counter decreased")
		return e
	}
	usage := b.CPU.Usage - a.CPU.Usage
	e.UsageUS = &usage
	e.PressurePct = pressureDelta(a.PSI, b.PSI, duration)
	if a.PSI != nil && b.PSI != nil && e.PressurePct == nil {
		e.Issues = append(e.Issues, "CPU pressure counter decreased or exceeded elapsed time")
	}
	if a.Quota != b.Quota {
		e.Issues = append(e.Issues, "cpu.max changed during this interval")
		return e
	}
	e.Quota = b.Quota
	x, y := a.CPU.Band, b.CPU.Band
	if x != nil && y != nil {
		if x.Periods > y.Periods || x.Throttled > y.Throttled || x.Time > y.Time {
			e.Issues = append(e.Issues, "bandwidth counter decreased")
			return e
		}
		e.Bandwidth = &Bandwidth{Periods: y.Periods - x.Periods, Throttled: y.Throttled - x.Throttled, Time: y.Time - x.Time}
	} else if e.Quota != "" {
		e.Issues = append(e.Issues, "bandwidth counters unavailable")
	}
	if a.Local != nil && b.Local != nil {
		if *a.Local <= *b.Local {
			delay := *b.Local - *a.Local
			e.LocalDelayUS = &delay
		} else {
			e.Issues = append(e.Issues, "runqueue throttled counter decreased")
		}
	}
	return e
}

func pressureDelta(a, b *uint64, duration time.Duration) *float64 {
	if a == nil || b == nil || *b < *a || duration <= 0 {
		return nil
	}
	percent := float64(*b-*a) / (float64(duration) / float64(time.Microsecond)) * 100
	// Small boundary errors are possible because pressure and timestamps are read in sequence.
	if percent > 105 {
		return nil
	}
	percent = min(100, percent)
	return &percent
}
