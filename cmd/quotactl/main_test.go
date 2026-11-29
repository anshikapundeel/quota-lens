package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"quota-lens/internal/diagnostic"
)

func TestOfflineCLI(t *testing.T) {
	dir := t.TempDir()
	cpu, requests, latency := filepath.Join(dir, "cpu.json"), filepath.Join(dir, "requests.ndjson"), filepath.Join(dir, "latency.json")
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	capture := diagnostic.Capture{
		Version: 1, Workload: "test-service", Interval: time.Second, HostHierarchy: true,
		Scopes: []string{"/api", "/"},
		Samples: []diagnostic.Sample{
			{At: start, Scopes: []diagnostic.Reading{
				{Generation: 1, Quota: "50000 100000", CPU: &diagnostic.CPU{Usage: 1, Band: new(diagnostic.Bandwidth)}},
				{Generation: 1, CPU: &diagnostic.CPU{Usage: 2}},
			}},
			{At: start.Add(time.Second), Elapsed: time.Second, Scopes: []diagnostic.Reading{
				{Generation: 1, Quota: "50000 100000", CPU: &diagnostic.CPU{Usage: 100, Band: &diagnostic.Bandwidth{Periods: 10, Throttled: 8, Time: 12000}}},
				{Generation: 1, CPU: &diagnostic.CPU{Usage: 300}},
			}},
		},
	}
	if err := writeNew(cpu, &capture); err != nil {
		t.Fatal(err)
	}
	var events bytes.Buffer
	encode := json.NewEncoder(&events).Encode
	for i := 0; i < 100; i++ {
		offer := start.Add(time.Duration(i) * time.Millisecond)
		if err := encode(diagnostic.Request{Offered: offer, Completed: offer.Add(220 * time.Millisecond), OK: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(requests, events.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	invoke := func(args ...string) error {
		out.Reset()
		errOut.Reset()
		return run(context.Background(), args, &out, &errOut)
	}
	args := []string{"bucket", "--capture", cpu, "--requests", requests, "--profile", "mix", "--out", latency}
	if err := invoke(args...); err != nil {
		t.Fatal(err)
	}
	if err := invoke(args...); err == nil {
		t.Fatal("bucket should preserve existing output")
	}
	if err := invoke("report", "--capture", cpu, "--latency", latency); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"target_quota_throttling", "above_slo", "1\n", "controlled rerun"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("report did not contain %q:\n%s", want, &out)
		}
	}
	if err := invoke("report", "--capture", cpu, "--latency", latency, "--format", "json"); err != nil {
		t.Fatal(err)
	}
	var report diagnostic.Report
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || len(report.Windows) != 1 || report.Windows[0].Latency != "above_slo" {
		t.Fatalf("unexpected JSON report: %v %s", err, &out)
	}
}
