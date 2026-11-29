package diagnostic

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var testOptions = AnalysisOptions{SLOMS: 80, MinRequests: 100, PSIPct: 5}

func example() *Capture {
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return &Capture{
		Version: Version, Workload: "api", Interval: 2 * time.Second, HostHierarchy: true,
		Scopes: []string{"/parent/api", "/parent", "/"},
		Samples: []Sample{
			{At: t0, NodePSI: ptr(0), Scopes: []Reading{reading(100, "50000 100000"), reading(200, "max 100000"), reading(300, "")}},
			{At: t0.Add(2 * time.Second), Elapsed: 2 * time.Second, NodePSI: ptr(2000), Scopes: []Reading{reading(200, "50000 100000"), reading(400, "max 100000"), reading(700, "")}},
		},
	}
}

func reading(usage uint64, quota string) Reading {
	r := Reading{Generation: 1, CPU: &CPU{Usage: usage}, Quota: quota, PSI: ptr(2), Local: ptr(0)}
	if quota != "" {
		r.CPU.Band = &Bandwidth{Periods: usage}
	}
	return r
}

func ptr(value uint64) *uint64 { return &value }

func TestMechanisms(t *testing.T) {
	tests := []struct {
		name, want string
		configure  func(*Capture)
	}{
		{"high usage alone", NoSignal, func(c *Capture) { c.Samples[1].Scopes[0].CPU.Usage = 2_000_000 }},
		{"leaf quota", TargetQuota, func(c *Capture) { c.Samples[1].Scopes[0].CPU.Band.Throttled = 1 }},
		{"ancestor quota without leaf delay", AncestorOnly, func(c *Capture) {
			c.Samples[0].Scopes[1].Quota = "50000 100000"
			c.Samples[1].Scopes[1].Quota = "50000 100000"
			c.Samples[1].Scopes[1].CPU.Band.Throttled = 1
		}},
		{"inherited quota with leaf delay", Inherited, func(c *Capture) {
			c.Samples[0].Scopes[1].Quota = "50000 100000"
			c.Samples[1].Scopes[1].Quota = "50000 100000"
			c.Samples[1].Scopes[1].CPU.Band.Time = 8000
			c.Samples[1].Scopes[0].Local = ptr(6000)
		}},
		{"hidden ancestor", RunqueueOnly, func(c *Capture) {
			c.HostHierarchy = false
			c.Samples[1].Scopes[0].Local = ptr(6000)
		}},
		{"pressure with no throttling", Contention, func(c *Capture) {
			c.Samples[1].NodePSI = ptr(200_000)
			c.Samples[1].Scopes[0].PSI = ptr(140_000)
		}},
		{"pressure with invisible ancestors", Pressure, func(c *Capture) {
			c.HostHierarchy = false
			c.Samples[1].NodePSI = ptr(200_000)
			c.Samples[1].Scopes[0].PSI = ptr(140_000)
		}},
		{"leaf cgroup replaced", Insufficient, func(c *Capture) {
			c.Samples[1].Scopes[0].Generation++
			c.Samples[1].Scopes[0].CPU.Band.Throttled = 1
		}},
		{"quota changed", VisibleOnly, func(c *Capture) {
			c.Samples[1].Scopes[0].Quota = "100000 100000"
			c.Samples[1].Scopes[0].CPU.Band.Throttled = 1
		}},
		{"bandwidth reset", VisibleOnly, func(c *Capture) { c.Samples[1].Scopes[0].CPU.Band.Periods = 0 }},
		{"invalid pressure counter", Insufficient, func(c *Capture) { c.Samples[1].Scopes[0].PSI = ptr(1) }},
		{"observer stalled", Insufficient, func(c *Capture) { c.Samples[1].ReadTime = time.Second }},
		{"missed sampling slots", Insufficient, func(c *Capture) { c.Samples[1].Elapsed = 5 * time.Second }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := example()
			tt.configure(c)
			report, err := Analyze(c, nil, testOptions)
			if err != nil {
				t.Fatal(err)
			}
			window := report.Windows[0]
			if window.Mechanism != tt.want || window.Latency != "not_supplied" {
				t.Fatalf("mechanism=%s latency=%s issues=%v", window.Mechanism, window.Latency, window.Issues)
			}
		})
	}
}

func TestBucketingAndComparing(t *testing.T) {
	before, after := example(), example()
	before.Samples[1].Scopes[0].CPU.Band.Throttled = 1
	after.Samples[0].Scopes[0].Quota = "max 100000"
	after.Samples[1].Scopes[0].Quota = "max 100000"
	a := traffic(t, before, 140*time.Millisecond, 120)
	b := traffic(t, after, 8*time.Millisecond, 120)
	report, err := Analyze(before, a, testOptions)
	if err != nil {
		t.Fatal(err)
	}
	w := report.Windows[0]
	if w.Latency != "above_slo" || w.P99 == nil || w.P99.LowerMS != 125 || *w.P99.UpperMS != 160 {
		t.Fatalf("unexpected tail %+v", w)
	}
	result, err := Compare(before, a, after, b, testOptions)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Comparable || result.TailChange != "lower_bucket" || result.After.GoodputPerSecond != 60 {
		t.Fatalf("unexpected comparison %+v", result)
	}
	b.Windows[0].Offered *= 2
	result, err = Compare(before, a, after, b, testOptions)
	if err != nil || result.Comparable || result.TailChange != "unresolved" {
		t.Fatalf("changed load should gate inference: %+v %v", result, err)
	}
	b.Profile = "another-mix"
	if _, err := Compare(before, a, after, b, testOptions); err == nil {
		t.Fatal("expected a mismatched profile error")
	}
}

func TestLatencyInputAndEvidenceBoundaries(t *testing.T) {
	c := example()
	// Offers and completions can cross capture boundaries. A completion exactly at the end is outside.
	start, end := c.Samples[0].At, c.Samples[1].At
	var events bytes.Buffer
	write := json.NewEncoder(&events).Encode
	for _, event := range []Request{
		{Offered: start.Add(-time.Millisecond), Completed: start.Add(time.Millisecond), OK: true},
		{Offered: start, Completed: start.Add(3 * time.Millisecond), OK: false},
		{Offered: end.Add(-time.Millisecond), Completed: end, OK: true},
	} {
		if err := write(event); err != nil {
			t.Fatal(err)
		}
	}
	latency, err := Bucket(c, "mix", &events)
	if err != nil {
		t.Fatal(err)
	}
	w := latency.Windows[0]
	if w.Offered != 2 || w.Successful != 1 || w.Failed != 1 || w.Buckets[1] != 1 {
		t.Fatalf("wrong boundary counts: %+v", w)
	}
	report, err := Analyze(c, latency, testOptions)
	if err != nil || report.Windows[0].Latency != "too_few_successes" {
		t.Fatalf("wanted low sample warning: %+v %v", report, err)
	}

	overflow := make([]uint64, len(latencyBounds)+1)
	overflow[len(overflow)-1] = 100
	tail := p99(overflow, 100)
	if tail.LowerMS != 5000 || tail.UpperMS != nil {
		t.Fatalf("overflow requires an open-ended estimate: %+v", tail)
	}

	latency = traffic(t, c, 63*time.Millisecond, 100)
	opts := testOptions
	opts.SLOMS = 60
	report, err = Analyze(c, latency, opts)
	if err != nil || report.Windows[0].Latency != "unresolved_at_bucket_resolution" {
		t.Fatalf("objective within a bucket must be unresolved: %+v %v", report, err)
	}

	latency.Windows[0].Buckets[0] = math.MaxUint64
	if _, err := Analyze(c, latency, opts); err == nil {
		t.Fatal("expected histogram overflow to be rejected")
	}
	invalid := `{"offered_at":"2026-01-02T03:04:05Z","completed_at":"2026-01-02T03:04:05Z"}`
	if _, err := Bucket(c, "mix", strings.NewReader(invalid)); err == nil {
		t.Fatal("expected missing request status error")
	}
	c.Samples[1].At = c.Samples[1].At.Add(time.Second)
	if _, err := Bucket(c, "mix", strings.NewReader("")); err == nil {
		t.Fatal("expected clock discontinuity to prevent alignment")
	}
	report, err = Analyze(c, nil, testOptions)
	if err != nil || len(report.Windows[0].Issues) == 0 {
		t.Fatalf("clock changes should remain visible in a kernel-only report: %+v %v", report, err)
	}
}

func traffic(t *testing.T, capture *Capture, delay time.Duration, count int) *Latency {
	t.Helper()
	var events bytes.Buffer
	encoder := json.NewEncoder(&events)
	for i := 0; i < count; i++ {
		offer := capture.Samples[0].At.Add(time.Duration(i) * time.Millisecond)
		if err := encoder.Encode(Request{Offered: offer, Completed: offer.Add(delay), OK: true}); err != nil {
			t.Fatal(err)
		}
	}
	out, err := Bucket(capture, "mix", &events)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCounterReadingAndCgroupReplacement(t *testing.T) {
	root := t.TempDir()
	group := filepath.Join(root, "service")
	if err := os.Mkdir(group, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(group, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := reader{path: group}
	write("cpu.stat", "usage_usec 351\nuser_usec 107\nnr_periods 39\nnr_throttled 8\nthrottled_usec 543\n")
	write("cpu.max", "50000 100000\n")
	write("cpu.pressure", "some avg10=0.50 total=433\nfull avg10=0.00 total=0\n")
	first := read.sample()
	if first.Generation != 1 || first.CPU == nil || first.CPU.Band == nil || first.CPU.Band.Time != 543 ||
		first.PSI == nil || *first.PSI != 433 || first.Local != nil || len(first.Issues) != 0 {
		t.Fatalf("bad first reading: %+v", first)
	}
	if err := os.Rename(group, filepath.Join(root, "old-service")); err != nil {
		t.Fatal(err)
	}
	if missing := read.sample(); missing.Generation != 0 || len(missing.Issues) == 0 {
		t.Fatalf("a replaced cgroup must invalidate its reading: %+v", missing)
	}
	if err := os.Mkdir(group, 0o700); err != nil {
		t.Fatal(err)
	}
	write("cpu.stat", "usage_usec 5\nnr_periods 2\n")
	second := read.sample()
	if second.Generation != 2 || second.CPU != nil {
		t.Fatalf("partial counters must fail closed: %+v", second)
	}
	if _, _, err := hierarchy(group, filepath.Join(root, "service-other")); err == nil {
		t.Fatal("prefix match is not sufficient for cgroup containment")
	}
}
