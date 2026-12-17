#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11"
# dependencies = ["matplotlib"]
# ///
"""Plot media results of several controllers side by side.

Usage: scripts/plot.py [-o PLOT_DIR] [-m MODE ...] LABEL=PREFIX[@PROFILE] ...

PREFIX is a results directory (NETSIM_OUT) or the common prefix of several,
e.g. out/copa-f00c1fbe matches out/copa-f00c1fbe-run1, -run2, ... Each
directory holds the CSVs of TestRoQ (one controller) or TestWebRTC. WebRTC
results have no RoQ mode and appear in the plots of every mode. PROFILE picks
one TestWebRTC profile, such as gcc-twcc, or TestRoQ controller, such as
cc=copa, and is required if PREFIX holds several.

Writes to PLOT_DIR (default out/plots):
  summary_<mode>.png         util, p50 and p95 frame delay per scenario phase,
                             marker at the median run, bar over the run range
  <mode>/<scenario>.png      received rate and frame delay over time, all runs
"""

import argparse
import csv
import glob
import math
import os
import statistics
from collections import defaultdict

import matplotlib.pyplot as plt

COLORS = ["#257de0", "#f47230", "#00b894", "#f2a600", "#ee7fac", "#008a17", "#6a4ce2", "#ec4647"]
MODES = ["datagram", "datagram-deadline", "stream-per-frame", "stream-per-frame-deadline"]
TEXT = "#191919"
MUTED = "#666666"
GRID = "#e5e5e5"

plt.rcParams.update({
    "font.size": 8,
    "axes.edgecolor": MUTED,
    "axes.labelcolor": TEXT,
    "axes.grid": True,
    "grid.color": GRID,
    "grid.linewidth": 0.6,
    "axes.spines.top": False,
    "axes.spines.right": False,
    "xtick.color": MUTED,
    "ytick.color": MUTED,
    "legend.frameon": False,
})


def read(path):
    with open(path) as f:
        return list(csv.DictReader(f))


def pct(values, p):
    if not values:
        return math.nan
    values = sorted(values)
    return values[min(len(values) - 1, int(p * len(values)))]


def run_dirs(prefix):
    dirs = sorted(d for d in glob.glob(glob.escape(prefix) + "-run*") if os.path.isdir(d))
    if dirs:
        return dirs
    if os.path.isdir(prefix) and glob.glob(os.path.join(glob.escape(prefix), "*_bitrate.csv")):
        return [prefix]
    raise SystemExit(f"no results for {prefix}")


def smooth(values, n):
    """Return the moving average of values over the last n samples."""
    out, acc = [], 0.0
    for i, v in enumerate(values):
        acc += v
        if i >= n:
            acc -= values[i - n]
        out.append(acc / min(i + 1, n))
    return out


def parse_name(name):
    """Return (mode, scenario, profile) of a test name, mode None for WebRTC."""
    parts = name.split("_")
    if parts[0] == "TestRoQ":
        return parts[2], "_".join(parts[3:]), parts[1]
    return None, "_".join(parts[2:]), parts[1]


class Run:
    def __init__(self, base):
        self.bitrate = read(base + "_bitrate.csv")
        self.frames = read(base + "_frames.csv")
        link = base + "_link.csv"
        self.link = [(float(r["time_s"]), float(r["capacity_bps"])) for r in read(link)] if os.path.exists(link) else []
        cross = base + "_cross.csv"
        self.cross = [(float(r["start_s"]), float(r["end_s"]), float(r["rx_bps"])) for r in read(cross)] if os.path.exists(cross) else []

    def phases(self):
        if len(self.link) < 2:
            return [(0.0, math.inf, math.nan)]
        return [(self.link[i][0], self.link[i + 1][0], self.link[i][1]) for i in range(len(self.link) - 1)]

    def summary(self, start, end, capacity):
        rx = [float(r["received_bps"]) for r in self.bitrate if start <= float(r["time_s"]) < end]
        delays = [float(r["delay_ms"]) for r in self.frames
                  if start <= float(r["sent_s"]) < end and r["delay_ms"] not in ("", "NaN")]
        mean_rx = statistics.mean(rx) if rx else math.nan
        return {"util": mean_rx / capacity if capacity else math.nan,
                "p50": pct(delays, 0.5), "p95": pct(delays, 0.95)}


def load(prefix, profile):
    """Return {(mode, scenario): [Run]} over all run directories of prefix."""
    runs = defaultdict(list)
    profiles = set()
    for d in run_dirs(prefix):
        for path in sorted(glob.glob(os.path.join(d, "*_bitrate.csv"))):
            base = path[: -len("_bitrate.csv")]
            mode, scenario, p = parse_name(os.path.basename(base))
            if p is not None:
                profiles.add(p)
                if profile and p != profile:
                    continue
            runs[(mode, scenario)].append(Run(base))
    if not profile and len(profiles) > 1:
        raise SystemExit(f"{prefix} holds profiles {', '.join(sorted(profiles))}, pick one with @PROFILE")
    return runs


def scenarios_for(data, mode):
    """Return {scenario: [(label, color, [Run])]} for one mode."""
    out = defaultdict(list)
    for label, color, runs in data:
        for (m, scenario), rs in runs.items():
            if m == mode or m is None:
                out[scenario].append((label, color, rs))
    return dict(sorted(out.items(), key=lambda kv: scenario_key(kv[0])))


def scenario_key(name):
    order = ["bdp=1,", "bdp=2,", "bdp=10,", "step", "reno-20s,bdp=1,", "reno-20s,bdp=10,", "reno-60s,bdp=2,", "reno-60s,bdp=10,"]
    for i, prefix in enumerate(order):
        if name.startswith(prefix):
            return (i, name)
    return (len(order), name)


def plot_timeseries(path, title, entries):
    fig, (ax_rate, ax_delay) = plt.subplots(2, 1, figsize=(8, 5), sharex=True, layout="constrained")
    link = next((r.link for _, _, rs in entries for r in rs if r.link), [])
    if link:
        xs, ys = [], []
        for i, (t, c) in enumerate(link):
            end = link[i + 1][0] if i + 1 < len(link) else t
            xs += [t, end]
            ys += [c / 1e6, c / 1e6]
        ax_rate.plot(xs, ys, color=MUTED, linewidth=1.2, linestyle=(0, (4, 2)), label="capacity")
    for label, color, rs in entries:
        for i, r in enumerate(rs):
            t = [float(x["time_s"]) for x in r.bitrate]
            rx = smooth([float(x["received_bps"]) / 1e6 for x in r.bitrate], 5)
            ax_rate.plot(t, rx, color=color, linewidth=1, alpha=0.8, label=label if i == 0 else None)
            for s, e, bps in r.cross:
                ax_rate.plot([s, e], [bps / 1e6] * 2, color=color, linewidth=2, linestyle=(0, (1, 1)),
                             label=f"Reno vs {label}" if i == 0 else None)
            fr = [(float(x["sent_s"]), float(x["delay_ms"])) for x in r.frames if x["delay_ms"] not in ("", "NaN")]
            ax_delay.plot([f[0] for f in fr], [f[1] for f in fr], color=color, linewidth=0.8, alpha=0.7)
    ax_rate.set_ylabel("received rate (Mbit/s, 0.5 s mean)")
    ax_rate.set_ylim(bottom=0)
    ax_rate.legend(loc="upper left", bbox_to_anchor=(1.01, 1), fontsize=7)
    ax_delay.set_ylabel("frame delay (ms)")
    ax_delay.set_yscale("log")
    ax_delay.set_xlabel("time (s), frame delay by send time")
    ax_rate.set_title(title, loc="left", color=TEXT)
    fig.savefig(path, dpi=150)
    plt.close(fig)


def plot_summary(path, title, scenarios):
    rows = []  # (row label, [(label, color, [summary per run])])
    for scenario, entries in scenarios.items():
        phases = next(r.phases() for _, _, rs in entries for r in rs)
        for s, e, c in phases:
            name = scenario.replace(",headDrop=false", "")
            row = name if math.isinf(e) else f"{name} {s:.0f}-{e:.0f}s"
            rows.append((row, [(label, color, [r.summary(s, e, c) for r in rs]) for label, color, rs in entries]))
    labels = []
    for _, entries in rows:
        for label, color, _ in entries:
            if (label, color) not in labels:
                labels.append((label, color))
    metrics = [("util", "util (rx / capacity)", False), ("p50", "p50 frame delay (ms)", True),
               ("p95", "p95 frame delay (ms)", True)]
    fig, axes = plt.subplots(1, 3, figsize=(11, 0.32 * len(rows) + 1.2), sharey=True, layout="constrained")
    step = 0.7 / max(1, len(labels))
    for ax, (key, xlabel, log) in zip(axes, metrics):
        for y, (_, entries) in enumerate(rows):
            for label, color, sums in entries:
                vals = [x[key] for x in sums if not math.isnan(x[key])]
                if not vals:
                    continue
                k = labels.index((label, color))
                yy = y - 0.35 + step * (k + 0.5)
                ax.plot([min(vals), max(vals)], [yy, yy], color=color, linewidth=2.5, alpha=0.5,
                        solid_capstyle="round")
                ax.plot([statistics.median(vals)], [yy], "o", color=color, markersize=4,
                        markeredgecolor="white", markeredgewidth=0.6)
        ax.set_xlabel(xlabel)
        if log:
            ax.set_xscale("log")
        ax.grid(axis="y", visible=False)
        for y in range(len(rows)):
            if y % 2 == 0:
                ax.axhspan(y - 0.5, y + 0.5, color="#f5f5f5", zorder=0, linewidth=0)
    axes[0].set_yticks(range(len(rows)), [r[0] for r in rows])
    axes[0].set_ylim(len(rows) - 0.5, -0.5)
    handles = [plt.Line2D([], [], color=c, marker="o", linewidth=2.5, label=lbl) for lbl, c in labels]
    fig.legend(handles=handles, loc="outside upper right", ncols=len(labels))
    fig.suptitle(title, x=0.01, ha="left", color=TEXT)
    fig.savefig(path, dpi=150)
    plt.close(fig)


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("series", nargs="+", metavar="LABEL=PREFIX")
    ap.add_argument("-o", "--out", default="out/plots")
    ap.add_argument("-m", "--mode", action="append", choices=MODES, help="RoQ modes to plot (default all)")
    ap.add_argument("--no-timeseries", action="store_true", help="only write the summary plots")
    args = ap.parse_args()

    data = []
    for i, s in enumerate(args.series):
        label, _, prefix = s.partition("=")
        if not prefix:
            label, prefix = os.path.basename(s), s
        prefix, _, profile = prefix.partition("@")
        data.append((label, COLORS[i % len(COLORS)], load(prefix, profile)))
    modes = args.mode or [m for m in MODES if any(k[0] == m for _, _, runs in data for k in runs)] or [None]
    for mode in modes:
        scenarios = scenarios_for(data, mode)
        if not scenarios:
            continue
        name = mode or "webrtc"
        os.makedirs(args.out, exist_ok=True)
        plot_summary(os.path.join(args.out, f"summary_{name}.png"), f"RoQ {name}: per scenario phase", scenarios)
        if args.no_timeseries:
            continue
        os.makedirs(os.path.join(args.out, name), exist_ok=True)
        for scenario, entries in scenarios.items():
            plot_timeseries(os.path.join(args.out, name, f"{scenario}.png"), f"{name}, {scenario}", entries)
        print(f"{name}: {len(scenarios)} scenarios")


if __name__ == "__main__":
    main()
