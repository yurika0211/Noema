#!/usr/bin/env python3
"""Collect local synthetic counters. Emit nothing on stdout unless all three suites pass."""

import argparse
import json
import os
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
SUITES = {
    "contact": ("decisions", "TestLabContactReplay"),
    "continuity": ("estuary", "TestLabContinuityReplay"),
    "activity": ("activity", "TestLabActivityReplay"),
}


def collect(race):
    env = dict(os.environ, GOWORK="off", GOPROXY="off", GOTOOLCHAIN="local")
    tests = "|".join(name for _, name in SUITES.values())
    cmd = ["go", "test", "-json", "-count=1", "-mod=readonly", "-run", f"^({tests})$"]
    if race:
        cmd.append("-race")
    cmd.extend(f"./internal/{package}" for package, _ in SUITES.values())
    run = subprocess.run(cmd, cwd=ROOT, env=env, stdout=subprocess.PIPE, text=True)
    if run.returncode:
        sys.stderr.write(run.stdout)
        raise SystemExit(run.returncode)
    reports = {}
    passed = set()
    for line in run.stdout.splitlines():
        event = json.loads(line)
        identity = (event["Package"].rsplit("/", 1)[-1], event.get("Test"))
        if event["Action"] == "pass":
            passed.add(identity)
        _, found, summary = event.get("Output", "").partition("NOEMA_LAB ")
        if not found:
            continue
        suite, raw = summary.split(" ", 1)
        if suite in reports or SUITES.get(suite) != identity:
            raise SystemExit(f"Unexpected or duplicate report from {identity}")
        reports[suite] = json.loads(raw)
    if reports.keys() != SUITES.keys() or not passed.issuperset(SUITES.values()):
        raise SystemExit("Missing or skipped replay suite")
    return reports


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--race", action="store_true", help="enable the Go race detector")
    args = parser.parse_args()
    counters = collect(args.race)
    c, h, a = (counters[key] for key in ("contact", "continuity", "activity"))
    steps = a["successful_steps"]
    report = {
        "scope": "synthetic_local_replay",
        "race": args.race,
        "counters": counters,
        "ratios": {
            "attribution_error": 1 - h["correct_subject_and_text"] / h["retrieved"],
            "source_coverage": h["sourced"] / h["retrieved"],
            "correction_regression": 1 - h["corrections_retained"] / h["correct"],
            "session_recovery": h["state_recoveries"] / h["sessions"],
            "cross_session_recovery": h["cross_session_recoveries"] / h["session_transitions"],
            "proactive_delivery": (c["explore"] + c["invite"]) / c["triggers"],
            "expected_silence": c["observed_silent"] / c["expected_silent"],
            "explained_decisions": c["explained"] / c["triggers"],
            "failures_with_injected_outages": a["failed_steps"] / (steps + a["failed_steps"]),
        },
        "per_successful_activity_step": {
            "model_tokens": a["model_tokens"] / steps,
            "processing_us": a["processing_us"] / steps,
        },
        "unmeasured": [
            "paid_provider_quality_or_cost", "real_user_disturbance",
            "persona_drift", "external_controls_or_publication", "long_term_beta",
        ],
    }
    print(json.dumps(report, sort_keys=True, indent=2))


if __name__ == "__main__":
    main()
