#!/usr/bin/env python3
"""Show scenarios against profiles as a markdown table.

Usage: scripts/matrix.py [-m METRIC ...] [-p PROFILE ...] [-s range|median] PREFIX ...

PREFIX matches the analyze.py outputs of scripts/run.sh, e.g. out/base-647932e
reads out/base-647932e*-run<i>.txt. A profile is a TestWebRTC profile such as
gcc-twcc or a TestRoQ controller and mode such as cc=copa/datagram. Each row
is a scenario phase, each cell holds the metrics over all runs of that
profile, as range (default) or median. Metrics are columns of analyze.py
(default util and p95). -p picks and orders the profiles. Each cell starts
with its rating by the pass criteria in rating.py.
"""

import argparse
import collections
import glob
import math
import re
import statistics

import rating

FORMATS = {"cap": "{:.2f}", "target": "{:.2f}", "rx": "{:.2f}", "util": "{:.2f}", "frames": "{:.0f}",
           "lost": "{:.0f}", "incomplete": "{:.0f}", "p50": "{:.0f}", "p95": "{:.0f}", "max": "{:.0f}",
           "undecodable": "{:.0f}", "freeze": "{:.0f}", "recovery": "{:.1f}"}


CONTROLLERS = ["gcc", "copa", "bwe", "legacy", "oracle", "reno"]
MODES = ["datagram", "datagram-deadline", "stream-per-frame", "stream-per-frame-deadline"]


def profile_key(profile):
    """Order WebRTC profiles before RoQ, then by controller, feedback and mode."""
    if profile.startswith("cc="):
        cc, mode = profile[3:].split("/", 1)
        return (1, CONTROLLERS.index(cc) if cc in CONTROLLERS else 9, MODES.index(mode) if mode in MODES else 9, profile)
    cc, _, fb = profile.partition("-")
    return (0, CONTROLLERS.index(cc) if cc in CONTROLLERS else 9, 0 if fb == "twcc" else 1, profile)


def split_test(name):
    """Return (profile, scenario) of a test name from analyze.py."""
    parts = name.split("_", 3)
    if parts[0] == "TestRoQ":
        return f"{parts[1]}/{parts[2]}", parts[3]
    return parts[1], "_".join(parts[2:])


def read_run(path):
    """Yield (profile, scenario, phase, {metric: value}) of one analyze.py output."""
    with open(path) as f:
        lines = f.read().splitlines()
    columns = lines[1].split()
    test = None
    for line in lines[2:]:
        if line.startswith("Test"):
            test = split_test(line.strip())
            continue
        p = line.split()
        if test is None or not p or p[0] == "all":
            continue
        values = {c: float(v) for c, v in zip(columns[1:], p[1:len(columns)])}
        if "cross" in p:
            values["cross"] = float(p[p.index("cross") + 1])
        yield test[0], test[1], p[0], values


def find_runs(prefixes):
    """Return the run outputs of scripts/run.sh that match the prefixes."""
    return sorted({p for prefix in prefixes for p in glob.glob(prefix + "*-run*.txt")
                   if re.search(r"-run\d+\.txt$", p)})


def load(paths):
    """Return ({(scenario, phase, profile): [values per run]}, [(scenario, phase)], [profile])."""
    cells = collections.defaultdict(list)
    rows, profiles = {}, set()
    for path in paths:
        for profile, scenario, phase, values in read_run(path):
            values["run"] = path
            cells[(scenario, phase, profile)].append(values)
            rows.setdefault((scenario, float(phase.split("-")[0])), (scenario, phase))
            profiles.add(profile)
    return cells, [rows[k] for k in sorted(rows)], sorted(profiles, key=profile_key)


def cell(runs, metrics, stat):
    if not runs:
        return "-"
    out = []
    for m in metrics:
        fmt = FORMATS.get(m, "{:.2f}")
        v = [r[m] for r in runs if m in r and not math.isnan(r[m])]
        if not v:
            out.append("-")
        elif stat == "median":
            out.append(fmt.format(statistics.median(v)))
        else:
            lo, hi = fmt.format(min(v)), fmt.format(max(v))
            out.append(lo if lo == hi else f"{lo}–{hi}")
    return " / ".join(out)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("prefix", nargs="+")
    ap.add_argument("-m", "--metric", action="append", help="analyze.py column, repeatable")
    ap.add_argument("-p", "--profile", action="append", help="profile to show, repeatable")
    ap.add_argument("-s", "--stat", choices=["range", "median"], default="range")
    args = ap.parse_args()
    metrics = args.metric or ["util", "p95"]

    paths = find_runs(args.prefix)
    if not paths:
        ap.error("no run outputs match " + " ".join(args.prefix))
    cells, rows, profiles = load(paths)
    profiles = args.profile or profiles

    print(f"Cells: rating, {' / '.join(metrics)}, {args.stat} over runs\n")
    print("| scenario | phase | " + " | ".join(profiles) + " |")
    print("|---|---|" + "---|" * len(profiles))
    rater = rating.Rater(cells, rows)
    for scenario, phase in rows:
        vals = []
        for p in profiles:
            runs = cells.get((scenario, phase, p), [])
            r, _ = rater.cell(scenario, phase, runs)
            vals.append(("" if r is None else rating.NAMES[r] + " ") + cell(runs, metrics, args.stat))
        print(f"| {scenario} | {phase} | " + " | ".join(vals) + " |")


if __name__ == "__main__":
    main()
