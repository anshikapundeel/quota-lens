# Quota Lens

Quota Lens is an offline CLI that investigates CPU throttling for a service running in a Linux cgroup v2 hierarchy. It records target, ancestor, and node signals, then aligns them with local request timings. The report shows where quotas were hit, whether workload latency breached its objective in the same window, and which follow-up experiment would test the suspected explanation.

## Build

Go 1.23 or newer is sufficient. The Go code uses only the standard library.

```sh
GOTOOLCHAIN=local GOPROXY=off CGO_ENABLED=0 go build -trimpath -o quotactl ./cmd/quotactl
GOTOOLCHAIN=local GOPROXY=off go test -race ./...
```

Capture runs on Linux with cgroup v2. Bucketing, analysis, and comparison also run on macOS. The CLI reads local files and requires no daemon, cloud account, API key, or model.

## Investigate a workload

On the Linux node, identify the target workload's cgroup. Run this example from the **host** cgroup namespace with a PID visible on that host. Omit `--host-hierarchy` when the root is namespaced or you cannot verify coverage.

```sh
pid=1234
group="$(awk -F: '$1 == "0" {print $3}' "/proc/$pid/cgroup")"
test -n "$group" && test "$group" != / &&
  ./quotactl capture --workload checkout --cgroup "/sys/fs/cgroup$group" \
    --host-hierarchy --interval 2s --duration 30s --out checkout.cpu.json

./quotactl report --capture checkout.cpu.json
```

The collector needs read access to the target hierarchy and, for node pressure, `/proc/pressure/cpu`. Use `--cgroup-root` for a different cgroup v2 mount. Capture walks the selected path and its visible ancestors. It reads kernel files, holds a bounded number of samples in memory, and writes one private JSON artifact. It skips missed sampling slots and flags intervals whose gaps or read time make attribution unreliable. Existing output files are preserved.

To add request evidence, log one NDJSON record per offered request from the same clock domain. Use RFC 3339 UTC timestamps and include timeouts and other failures. `offered_at` is the request's start at the load source, including any queueing there that should count toward end-to-end latency. Unrecorded failures will bias the report. The following example contains one successful request and one timeout.

```json
{"offered_at":"2026-11-27T04:00:00.100Z","completed_at":"2026-11-27T04:00:00.123Z","ok":true}
{"offered_at":"2026-11-27T04:00:00.200Z","completed_at":"2026-11-27T04:00:01.700Z","ok":false}
```

```sh
./quotactl bucket --capture checkout.cpu.json --requests checkout.requests.ndjson \
  --profile checkout-steady-60rps-v1 --out checkout.latency.json

./quotactl report --capture checkout.cpu.json --latency checkout.latency.json \
  --slo-ms 80 --details
```

`bucket` counts offered requests by start time and completions by finish time. In-flight requests can make those counts differ at window boundaries. Use steady-state capture windows and match the workload label to the cgroup precisely. For a service distributed across multiple replicas, supply latency from the selected replica. Bucket alignment rejects a discontinuity between the collector's wall and monotonic clocks. Use synchronized clocks if the load source runs elsewhere.

For a comparison, repeat the capture and request bucketing under the same workload profile.

```sh
./quotactl compare --before checkout.cpu.json --before-latency checkout.latency.json \
  --after rerun.cpu.json --after-latency rerun.latency.json --slo-ms 80
```

Use `--format json` on `report` or `compare` for automation. Read the comparison verdict with the offered rate, success throughput, error share, and quota settings. The CLI checks declared profile, observed load and duration, and candidate goodput and error share. For an experiment, also keep the app build, request mix, CPU affinity, and other relevant conditions fixed while changing the suspected quota.

## Read the evidence

| Finding | What the capture supports |
|---|---|
| Target quota throttling | The selected cgroup's own CPU bandwidth counters advanced. |
| Inherited throttling supported | An ancestor's own bandwidth counters and the target's runqueue throttling counter advanced. The target's observed own bandwidth counters showed no enforcement. |
| Ancestor quota throttling | An ancestor hit its quota. Target exposure is unresolved. |
| Runqueue throttling source unknown | The target's runqueue throttling counter advanced. The visible own-quota evidence did not locate an enforcing scope. |
| Consistent with CPU contention | Target and node CPU pressure crossed the threshold without observed quota enforcement or runqueue throttling, and quota coverage was complete. Check CPU affinity and per-task scheduling delay. |
| Incomplete visibility or insufficient capture | Missing visibility, an unstable cgroup, pressure data gaps, or an unreliable interval prevent a stronger conclusion. |

CPU bandwidth counters are non-hierarchical. Where provided by the kernel, `cpu.stat.local` adds evidence about throttling experienced by the target's runqueues. Throttled microseconds can aggregate across runqueues. CPU pressure reports the share of time some work was stalled. Neither measurement represents delay for a particular request. [Linux cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html#cpu-interface-files), [Linux Pressure Stall Information](https://docs.kernel.org/accounting/psi.html)

P99 is the bucket containing the nearest-rank percentile over **successful** requests. The report requires at least 100 successes and shows error counts separately. An SLO inside the p99 bucket remains unresolved. The run comparison pools histogram counts across the capture and reports whether the p99 moved to a disjoint bucket. Repeat both conditions to estimate uncertainty across independent runs. Temporal overlap supports a hypothesis, and a controlled change provides stronger evidence.

Capture and latency artifacts contain workload names, cgroup paths, and timestamps. Review those fields before sharing. Clock offsets between machines, concurrent quota changes inside a sampling interval, missing ancestry, and traffic mix changes can limit attribution. This release covers CPU quota and pressure on a single Linux cgroup hierarchy.

## Reproduce local validation

On macOS or Linux with a Linux cgroup v2 Docker engine, use a cached arm64 or amd64 Alpine-based image. The script defaults to `nginx:1.27-alpine` and runs with image pulls disabled. Containers use the image's shell and BusyBox `time`. The workload runs on loopback in an isolated network namespace. The containers use separate cgroups, no published ports, no extra capabilities, and read-only root filesystems.

```sh
TRIALS=3 bash bench/local.sh ./results/local-validation
```

The test runs the same burst workload with a 250m quota and with no CPU quota, alternating the order across trials. It also runs an unlimited server with an injected application wait and an unlimited server without the observer. `ROUNDS` controls synthetic CPU work per request if your machine needs calibration. Every run retains raw counters, request events, derived reports, and process resource measurements in the results directory. See [local validation](verification/README.md) for the measured results and a saved replay.

## License

MIT. See [LICENSE](LICENSE).
