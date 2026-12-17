#!/usr/bin/env python3
"""Summarise the media CSVs written by the simulation tests.

Usage: scripts/analyze.py [-f FILTER] [OUT_DIR]

For each run (<test>_bitrate.csv, <test>_frames.csv and optional
<test>_link.csv) it prints one row for the whole run and one per link
capacity phase: mean target and received rate, utilization of the link,
frame delay percentiles, incomplete frames, decodability and recovery time. A
frame is decodable if it and every frame since the last keyframe are complete,
freeze is the longest span of undecodable frames in ms. Both are NaN for runs
without the keyframe column. Recovery is the time in s from the phase start
until the received rate over 1 s first reaches 0.8 of the usable rate, the
minimum of the capacity and the encoder's maximum rate, inf if it does not
within the phase. Runs with cross traffic
(<test>_cross.csv) add the mean rate of the cross flow in its phase.
"""

import argparse
import csv
import glob
import math
import os
import statistics
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rating  # noqa: E402

BIN_S = 0.1  # bin width of <test>_bitrate.csv
RECOVERY_WINDOW = 1.0  # s
RECOVERY_SHARE = 0.8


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


def mark_decodable(frames):
    """Set r["decodable"] on every frame, None without the keyframe column.
    The first frame counts as a keyframe."""
    broken = False
    for i, r in enumerate(frames):
        if "keyframe" not in r:
            r["decodable"] = None
            continue
        complete = r["complete"] == "true"
        if i == 0 or r["keyframe"] == "true":
            broken = not complete
        elif not complete:
            broken = True
        r["decodable"] = complete and not broken


def freeze_ms(frames, end):
    """Return the longest span from an undecodable frame to the next
    decodable one, or to end, in ms."""
    longest, since = 0.0, None
    for r in frames:
        t = float(r["sent_s"])
        if not r["decodable"] and since is None:
            since = t
        elif r["decodable"] and since is not None:
            longest, since = max(longest, t - since), None
    if since is not None and frames:
        longest = max(longest, min(end, float(frames[-1]["sent_s"])) - since)
    return longest * 1000


def recovery_s(bins, start, usable):
    """Return the seconds from start until the received rate, averaged over
    RECOVERY_WINDOW, first reaches RECOVERY_SHARE of usable, inf if it does not
    within bins."""
    rx = [float(r["received_bps"]) for r in bins]
    n = max(1, round(RECOVERY_WINDOW / BIN_S))
    for i in range(len(rx) - n + 1):
        if statistics.mean(rx[i:i + n]) >= RECOVERY_SHARE * usable:
            return float(bins[i]["time_s"]) - start
    return math.inf


def summarise(bitrate, frames, start, end, capacity, usable):
    b = [r for r in bitrate if start <= float(r["time_s"]) < end]
    f = [r for r in frames if start <= float(r["sent_s"]) < end]
    known = all(r["decodable"] is not None for r in f)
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
        "undecodable": sum(1 for r in f if not r["decodable"]) if known else math.nan,
        "freeze": freeze_ms(f, end) if known else math.nan,
        "recovery": recovery_s(b, start, usable) if usable else math.nan,
    }


COLUMNS = [
    ("phase", "{:>11}"), ("cap", "{:>5.2f}"), ("target", "{:>6.2f}"), ("rx", "{:>5.2f}"),
    ("util", "{:>5.2f}"), ("frames", "{:>6}"), ("lost", "{:>5}"), ("incomplete", "{:>10}"),
    ("p50", "{:>6.1f}"), ("p95", "{:>6.1f}"), ("max", "{:>6.1f}"),
    ("undecodable", "{:>11}"), ("freeze", "{:>6.0f}"), ("recovery", "{:>8.1f}"),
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
        mark_decodable(frames)
        print(name)
        ph = phases(run)
        cross = read(run + "_cross.csv") if os.path.exists(run + "_cross.csv") else []
        rows = [(f"{s:.0f}-{e:.0f}s", s, e, c) for s, e, c in ph]
        if len(ph) > 1:
            rows.insert(0, ("all", 0.0, math.inf, math.nan))
        for label, s, e, c in rows:
            usable = min(c, rating.encoder_max(name) * 1e6) if label != "all" else math.nan
            m = summarise(bitrate, frames, s, e, c, usable)
            m["phase"], m["cap"] = label, c / 1e6
            line = " ".join(fmt.format(m[name]) for name, fmt in COLUMNS)
            for x in cross:
                if (float(x["start_s"]), float(x["end_s"])) == (s, e):
                    line += f"  cross {float(x['rx_bps']) / 1e6:.2f}"
            print(line)


if __name__ == "__main__":
    main()
