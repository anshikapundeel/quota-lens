"""Check report findings against the conditions set in local.sh."""
import calendar
import json
import math
from pathlib import Path
import re
import sys
import time


def read(name):
    return json.loads((root / f"{name}.json").read_text())


def timestamp_ns(text):
    if not text.endswith("Z"):
        raise ValueError(f"expected UTC event timestamp, got {text!r}")
    whole, _, fraction = text[:-1].partition(".")
    seconds = calendar.timegm(time.strptime(whole, "%Y-%m-%dT%H:%M:%S"))
    return seconds * 10**9 + int(fraction.ljust(9, "0"))


def client_middle(name):
    # Clip by offered time, keeping late completions from the same request cohort.
    lines = (root / f"{name}.requests.ndjson").read_text().splitlines()
    events = [json.loads(line) for line in lines]
    start = min(timestamp_ns(event["offered_at"]) for event in events)
    successful = []
    offers = 0
    for event in events:
        offered = timestamp_ns(event["offered_at"])
        if not 4 * 10**9 <= offered - start < 16 * 10**9:
            continue
        offers += 1
        if event["ok"]:
            elapsed = timestamp_ns(event["completed_at"]) - offered
            successful.append(elapsed / 10**6)
    tail = sorted(successful)[math.ceil(0.99 * len(successful)) - 1]
    return {"offered": offers, "successes": len(successful), "p99_ms": round(tail, 3)}


def resources(name):
    log = (root / f"{name}.collector-time.txt").read_text()
    def value(label, kind):
        return kind(re.search(rf"{re.escape(label)}:\s+([0-9.]+)", log)[1])

    return {
        "user_cpu_s": value("User time (seconds)", float),
        "system_cpu_s": value("System time (seconds)", float),
        "peak_rss_kib": value("Maximum resident set size (kbytes)", int),
    }


root = Path(sys.argv[1])
trials = int(sys.argv[2])
cases = []
checks = []
paired_tail_changes = []
for trial in range(1, trials + 1):
    comparison = read(f"comparison-{trial}")
    for condition, side, expected_quota in (
        ("quota", "before", True), ("unlimited", "after", False)
    ):
        label = f"{condition}-{trial}"
        report = read(f"{label}.report")
        windows = report["windows"]
        positives = sum(w["mechanism"] == "target_quota_throttling" for w in windows)
        expected = len(windows) if expected_quota else 0
        checks.append((f"{label}: quota classification {positives}/{len(windows)}", positives == expected))
        cases.append({
            "case": label,
            "expected_target_quota": expected_quota,
            "observed_target_quota_windows": positives,
            "slo_breach_windows": sum(w["latency_status"] == "above_slo" for w in windows),
            "sampling_windows": len(windows),
            "report_summary": comparison[side],
            "collector": resources(label),
        })
    checks.append((f"trial {trial}: before and after pass the comparison checks",
                   comparison["comparable"]))
    paired_tail_changes.append({"trial": trial, "change": comparison["tail_change"]})

delayed = read("delayed-control.report")["windows"]
quota_windows = sum(w["mechanism"] == "target_quota_throttling" for w in delayed)
breaches = sum(w["latency_status"] == "above_slo" for w in delayed)
checks.append(("delayed control: baseline p99 breaches with no target quota finding",
               breaches > 0 and quota_windows == 0))
cases.append({
    "case": "delayed-control",
    "expected_target_quota": False,
    "observed_target_quota_windows": quota_windows,
    "slo_breach_windows": breaches,
    "sampling_windows": len(delayed),
    "collector": resources("delayed-control"),
})

result = {
    "cases": cases,
    "paired_tail_changes": paired_tail_changes,
    "observer_check_single_pair": {
        "observer_on": client_middle("unlimited-1"),
        "observer_off": client_middle("observer-off"),
    },
    "checks": [{"check": name, "passed": passed} for name, passed in checks],
}
(root / "validation.json").write_text(json.dumps(result, indent=2) + "\n")
for name, passed in checks:
    print(f"{'PASS' if passed else 'FAIL'} {name}")
if not all(passed for _, passed in checks):
    sys.exit(1)
