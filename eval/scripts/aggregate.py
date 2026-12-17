#!/usr/bin/env python3
"""Show the per-phase results of several runs side by side.

Usage: scripts/aggregate.py RUN.txt [RUN.txt ...]

Each RUN.txt is the output of scripts/analyze.py. Every line lists one
scenario phase with the values of all runs separated by slashes.
"""

import collections
import sys


def main():
    rows = collections.OrderedDict()
    for path in sys.argv[1:]:
        test = None
        with open(path) as f:
            for line in f:
                if line.startswith("Test"):
                    test = line.strip().split("_", 1)[1]
                    continue
                p = line.split()
                if not test or len(p) < 11 or p[0] == "all" or not p[0].endswith("s"):
                    continue
                cross = p[p.index("cross") + 1] if "cross" in p else ""
                rows.setdefault((test, p[0]), []).append(
                    {"rx": p[3], "util": p[4], "lost": p[6], "p50": p[8], "p95": p[9], "cross": cross})
    for (test, phase), runs in rows.items():
        cols = ["rx", "util", "p50", "p95", "lost"] + (["cross"] if runs[0]["cross"] else [])
        vals = "  ".join(f"{c} {'/'.join(r[c] for r in runs)}" for c in cols)
        print(f"{test:55} {phase:>7}  {vals}")


if __name__ == "__main__":
    main()
