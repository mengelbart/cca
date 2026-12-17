#!/usr/bin/env python3
"""Summarise the media CSVs written by the simulation tests.

Usage: scripts/analyze.py [-f FILTER] [OUT_DIR]

For each run (<test>_bitrate.csv, <test>_frames.csv and optional
<test>_link.csv) it prints one row for the whole run and one per link
capacity phase: mean target and received rate, utilization of the link,
frame delay percentiles and incomplete frames. Runs with cross traffic
(<test>_cross.csv) add the mean rate of the cross flow in its phase.
"""

import argparse
import csv
import glob
import math
import os
import statistics


def pct(values, p):
    if not values:
        return math.nan
    values = sorted(values)
    return values[min(len(values) - 1, int(p * len(values)))]


def mean(values):
    return statistics.mean(values) if values else math.nan


def read(path):
    with open(path) as f:
        return list(csv.DictReader(f))


def phases(run):
    """Return [(start, end, capacity_bps)] from <run>_link.csv, or one
    phase without capacity if it does not exist."""
    path = run + "_link.csv"
    if not os.path.exists(path):
        return [(0.0, math.inf, math.nan)]
    rows = [(float(r["time_s"]), float(r["capacity_bps"])) for r in read(path)]
    return [(rows[i][0], rows[i + 1][0], rows[i][1]) for i in range(len(rows) - 1)]


def summarise(bitrate, frames, start, end, capacity):
    b = [r for r in bitrate if start <= float(r["time_s"]) < end]
    f = [r for r in frames if start <= float(r["sent_s"]) < end]
    target = mean([float(r["target_bps"]) for r in b])
    received = mean([float(r["received_bps"]) for r in b])
    delays = [float(r["delay_ms"]) for r in f if r["delay_ms"] not in ("", "NaN")]
    return {
        "target": target / 1e6,
        "rx": received / 1e6,
        "util": received / capacity if capacity else math.nan,
        "frames": len(f),
        "lost": sum(1 for r in f if r["received_s"] == ""),
        "incomplete": sum(1 for r in f if r["complete"] != "true"),
        "p50": pct(delays, 0.5),
        "p95": pct(delays, 0.95),
        "max": max(delays) if delays else math.nan,
    }


COLUMNS = [
    ("phase", "{:>11}"), ("cap", "{:>5.2f}"), ("target", "{:>6.2f}"), ("rx", "{:>5.2f}"),
    ("util", "{:>5.2f}"), ("frames", "{:>6}"), ("lost", "{:>5}"), ("incomplete", "{:>10}"),
    ("p50", "{:>6.1f}"), ("p95", "{:>6.1f}"), ("max", "{:>6.1f}"),
]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("out", nargs="?", default="out")
    ap.add_argument("-f", "--filter", default="", help="only runs whose name contains this")
    args = ap.parse_args()

    print("rates in Mbit/s, delays in ms, util = rx / cap")
    print(" ".join(f"{name:>{int(fmt[3:].split('.')[0].rstrip('}'))}}" for name, fmt in COLUMNS))
    for path in sorted(glob.glob(os.path.join(args.out, "*_bitrate.csv"))):
        run = path[: -len("_bitrate.csv")]
        name = os.path.basename(run)
        if args.filter not in name:
            continue
        bitrate = read(path)
        frames = read(run + "_frames.csv")
        print(name)
        ph = phases(run)
        cross = read(run + "_cross.csv") if os.path.exists(run + "_cross.csv") else []
        rows = [(f"{s:.0f}-{e:.0f}s", s, e, c) for s, e, c in ph]
        if len(ph) > 1:
            rows.insert(0, ("all", 0.0, math.inf, math.nan))
        for label, s, e, c in rows:
            m = summarise(bitrate, frames, s, e, c)
            m["phase"], m["cap"] = label, c / 1e6
            line = " ".join(fmt.format(m[name]) for name, fmt in COLUMNS)
            for x in cross:
                if (float(x["start_s"]), float(x["end_s"])) == (s, e):
                    line += f"  cross {float(x['rx_bps']) / 1e6:.2f}"
            print(line)


if __name__ == "__main__":
    main()
