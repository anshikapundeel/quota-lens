# Local validation

Ran on 27 November 2026 on an Apple Silicon Mac using Docker Desktop's arm64 Linux VM and real cgroup v2 counters. The benchmark used a cached image, separate cgroups for the HTTP server and observer, and a loopback load generator. [Environment](environment.txt) · [Machine-readable results](results.json)

## Quota diagnosis and before-and-after comparison

Each of three alternating-order pairs used the same HTTP workload and offered approximately 60 requests per second. Each capture lasted 12 seconds with six 2-second intervals. The capped condition used a 250m CPU quota. All six conditions sustained approximately 60 successful requests per second with zero observed errors in the captured intervals.

| Experiment | p99 with 250m quota | p99 without quota | Target throttling windows |
|---|---:|---:|---|
| Pair 1 | (80, 100] ms | (8, 12] ms | 6/6 capped, 0/6 unlimited |
| Pair 2 | (20, 25] ms | (40, 50] ms | 6/6 capped, 0/6 unlimited |
| Pair 3 | (25, 32] ms | (12, 16] ms | 6/6 capped, 0/6 unlimited |

The first sampled interval in each capped run contained throttling evidence, at about 2.002 seconds into the capture. A report is available after capture finishes. P99 crossed the 80 ms objective only in the first capped run. Removing the quota lowered the measured p99 bucket in two pairs and raised it in one. The shared VM and three-run sample limit performance attribution. The classification counts apply to these workloads.

A separate end-to-end run of the final script passed all checks. It found throttling in 6/6 capped windows and 0/6 unlimited windows. P99 was (32, 40] ms capped and (40, 50] ms unlimited. The delayed control breached the SLO without a target quota finding. [Rerun results](rerun.json)

## Negative control, saturation, and observer cost

- **Injected application delay.** A server with unlimited CPU and a fixed 120 ms application wait breached the 80 ms p99 objective in all six intervals. Quota Lens reported zero target quota findings for this control.
- **Heavier calibration.** With 60,000 SHA-256 rounds per request at the same offered rate and quota, the initial calibration run recorded target throttling in six intervals. All six had too few successes for interval p99. The capture separately counted 720 offers, 78 successes, and 611 failures. Offers and completions use different timestamps, so requests crossing capture boundaries account for the differing totals. [CPU capture](replay/overload.cpu.json), [Latency buckets](replay/overload.latency.json)
- **Observer resources.** Across the six paired captures and delayed control, peak collector RSS was 6,248–6,376 KiB. BusyBox `time` displayed 0.00–0.03 CPU seconds per 12-second capture at centisecond precision.
- **Application impact spot check.** The middle 12 seconds of one unlimited run with the observer and one without each completed all 720 offered requests. Raw p99 was 11.799 ms with the observer and 21.703 ms without it. One non-simultaneous pair cannot isolate observer impact from normal variation.

## Replay pair 1 without Docker

From the project directory, build the native CLI and run the saved comparison.

```sh
GOTOOLCHAIN=local GOPROXY=off CGO_ENABLED=0 go build -o quotactl ./cmd/quotactl

./quotactl compare \
  --before verification/replay/before.cpu.json \
  --before-latency verification/replay/before.latency.json \
  --after verification/replay/after.cpu.json \
  --after-latency verification/replay/after.latency.json \
  --slo-ms 80
```

The saved [comparison JSON](replay/comparison.json) is the expected replay output with `--format json`. Unit and CLI replay tests cover target and ancestor quota evidence, missing data, cgroup replacement, counter resets, timing gaps, histogram boundaries, workload comparison checks, and output preservation.
