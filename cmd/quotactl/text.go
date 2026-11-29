package main

import (
	"bufio"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"quota-lens/internal/diagnostic"
)

func printReport(out io.Writer, report *diagnostic.Report, details bool) error {
	w := bufio.NewWriter(out)
	fmt.Fprintf(w, "Quota Lens report for %q\n", report.Workload)
	coverage := "visible hierarchy only"
	if report.HostHierarchy {
		coverage = "host hierarchy declared by operator"
	}
	fmt.Fprintf(w, "Scope coverage  %s\n", coverage)
	fmt.Fprintf(w, "p99 objective   %d ms (%d successes per window)\n", report.SLOMS, report.MinRequests)
	mechanisms, latency := make(map[string]int), make(map[string]int)
	coincident := 0
	for _, window := range report.Windows {
		mechanisms[window.Mechanism]++
		latency[window.Latency]++
		if hasQuotaEvidence(window.Mechanism) && window.Latency == "above_slo" {
			coincident++
		}
	}
	fmt.Fprintf(w, "CPU windows     %s\n", printCounts(mechanisms))
	fmt.Fprintf(w, "Latency windows %s\n", printCounts(latency))
	fmt.Fprintf(w, "Windows with quota evidence and p99 above objective  %d\n", coincident)
	fmt.Fprintln(w, "Window overlap supports a hypothesis. Confirm with a controlled rerun at comparable offered load.")

	shown := 0
	for _, window := range report.Windows {
		if !details && (shown == 5 || (!hasQuotaEvidence(window.Mechanism) && window.Latency != "above_slo" && window.Mechanism == diagnostic.NoSignal)) {
			continue
		}
		shown++
		fmt.Fprintf(w, "\n%s to %s  %s\n", window.Start.Format(time.RFC3339Nano), window.End.Format(time.RFC3339Nano), window.Mechanism)
		if window.Traffic != nil {
			fmt.Fprintf(w, "  Latency  %s (%s); %d offered, %d successful, %d failed\n",
				tailText(window.P99), window.Latency, window.Traffic.Offered, window.Traffic.Successful, window.Traffic.Failed)
		}
		if window.NodePSIPct != nil {
			fmt.Fprintf(w, "  Node CPU pressure  %.2f%% some\n", *window.NodePSIPct)
		}
		for _, scope := range window.Evidence {
			fmt.Fprintf(w, "  Scope %q", scope.Scope)
			if scope.Quota != "" {
				fmt.Fprintf(w, "  cpu.max=%q", scope.Quota)
			}
			if scope.UsageUS != nil {
				fmt.Fprintf(w, "  usage=%d µs", *scope.UsageUS)
			}
			if scope.Bandwidth != nil {
				fmt.Fprintf(w, "  periods=%d  throttled_periods=%d  throttled=%d µs", scope.Bandwidth.Periods, scope.Bandwidth.Throttled, scope.Bandwidth.Time)
			}
			if scope.PressurePct != nil {
				fmt.Fprintf(w, "  pressure=%.2f%% some", *scope.PressurePct)
			}
			if scope.LocalDelayUS != nil {
				fmt.Fprintf(w, "  runqueue_throttled=%d µs", *scope.LocalDelayUS)
			}
			fmt.Fprintln(w)
			for _, issue := range scope.Issues {
				fmt.Fprintf(w, "    %q\n", issue)
			}
		}
		for _, issue := range window.Issues {
			fmt.Fprintf(w, "  %q\n", issue)
		}
		fmt.Fprintf(w, "  Investigation  %s\n", nextStep(window.Mechanism))
	}
	if shown < len(report.Windows) {
		fmt.Fprintln(w, "\nUse --details to see every interval.")
	}
	return w.Flush()
}

func hasQuotaEvidence(mechanism string) bool {
	return mechanism == diagnostic.TargetQuota || mechanism == diagnostic.Inherited || mechanism == diagnostic.AncestorOnly
}

func nextStep(mechanism string) string {
	switch mechanism {
	case diagnostic.TargetQuota:
		return "Change only the target quota in staging and replay the same workload."
	case diagnostic.Inherited:
		return "Check the throttling ancestor and sibling load. Change only the ancestor quota in staging and replay."
	case diagnostic.AncestorOnly:
		return "Check whether the target was runnable during ancestor throttling. Capture target runqueue or scheduling evidence."
	case diagnostic.RunqueueOnly, diagnostic.VisibleOnly:
		return "Capture from the host cgroup namespace so the enforcing quota can be identified."
	case diagnostic.Pressure, diagnostic.Contention:
		return "Check CPU affinity and runnable delay. Repeat on isolated CPUs or a quiet node at the same load."
	case diagnostic.NoSignal:
		return "Inspect the application, downstream calls, I/O, or memory using the same incident window."
	default:
		return "Repeat with readable counters and a stable target; use a longer interval if sampling takes too long."
	}
}

func printComparison(out io.Writer, c *diagnostic.Comparison) error {
	w := bufio.NewWriter(out)
	fmt.Fprintf(w, "Quota Lens comparison for %q (profile %q)\n", c.Workload, c.Profile)
	fmt.Fprintf(w, "Comparable under report checks  %t\n", c.Comparable)
	fmt.Fprintf(w, "Observed p99 movement  %s\n", c.TailChange)
	writeRun := func(label string, r diagnostic.RunSummary) {
		fmt.Fprintf(w, "\n%s  %.2f s, %.2f offered/s, %.2f successes/s, %.2f%% errors, p99 %s\n",
			label, r.Seconds, r.OfferedPerSecond, r.GoodputPerSecond, r.ErrorPercent, tailText(r.P99))
		fmt.Fprintf(w, "  Target cpu.max  %q\n", r.TargetQuotas)
		fmt.Fprintf(w, "  CPU windows     %s\n", printCounts(r.Windows))
	}
	writeRun("Before", c.Before)
	writeRun("After", c.After)
	for _, issue := range c.Issues {
		fmt.Fprintf(w, "\nComparison issue  %s\n", issue)
	}
	fmt.Fprintln(w, "\nP99 uses pooled successful-request histograms. Repeat both conditions to estimate run-to-run variation.")
	return w.Flush()
}

func printCounts(counts map[string]int) string {
	var parts []string
	for _, key := range slices.Sorted(maps.Keys(counts)) {
		parts = append(parts, fmt.Sprintf("%s=%d", key, counts[key]))
	}
	return strings.Join(parts, ", ")
}

func tailText(tail *diagnostic.Tail) string {
	switch {
	case tail == nil:
		return "unavailable"
	case tail.UpperMS == nil:
		return fmt.Sprintf("> %d ms", tail.LowerMS)
	case tail.LowerMS == 0:
		return fmt.Sprintf("≤ %d ms", *tail.UpperMS)
	default:
		return fmt.Sprintf("(%d, %d] ms", tail.LowerMS, *tail.UpperMS)
	}
}
