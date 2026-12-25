"""Rate matrix cells with the pass criteria in the eval README.

Each run is rated per phase, the cell gets the median rating of its runs.
Delay limits are margins over the delay floor, the median p95 of the oracle
profile in the same scenario phase. Feedback interval variants without oracle
runs use the floor of their base scenario.
"""

import math
import re
import statistics
import sys

FAIL, MARGINAL, PASS = 0, 1, 2
NAMES = ["fail", "marginal", "pass"]

ENCODER_MAX = 1.5  # Mbit/s, syncodec default
ORACLE = "oracle"
FLOOR_FALLBACK = 50  # ms above the forward OWD, close to the oracle p95

# p95 margins over the floor in ms for (pass, marginal).
STEADY = (100, 300)
TRANSITION = (250, 550)
# Recovery time limits in s for (pass, marginal), see analyze.py.
RECOVERY = (2, 5)


def scenario_type(scenario):
    for t in ("step-up", "step", "drop", "staircase", "reno", "loss"):
        if scenario.startswith(t):
            return t
    return "steady"


def base_scenario(scenario):
    """Scenario name without the feedback interval of a variant."""
    return re.sub(r",fb=[^,]+$", "", scenario)


def encoder_max(scenario):
    """Encoder maximum in Mbit/s, scenario may also be a full test name."""
    fast = ("staircase", "rate=10Mbps", "rate=3Mbps")
    return 15.0 if any(f in scenario for f in fast) else ENCODER_MAX


def base_owd(scenario):
    """Forward one-way delay of the path in ms."""
    if "rtt=1ms" in scenario:
        return 0.5
    if scenario.startswith("staircase"):
        return 100.0 if "forwardOWD=100ms" in scenario else 50.0
    return 20.0


def grade(checks):
    """Rate a list of (pass, marginal) conditions, all must hold."""
    if all(p for p, _ in checks):
        return PASS
    if all(m for _, m in checks):
        return MARGINAL
    return FAIL


def rate_run(scenario, index, v, floor, rose=False):
    """Rate one run of phase number index, v holds the analyze.py metrics.
    rose is whether the usable rate rose at the start of the phase."""
    usable = min(v["cap"], encoder_max(scenario))
    u = v["rx"] / usable
    p95 = v["p95"]
    rec = v.get("recovery", 0.0)

    def delay(margins):
        return (p95 <= floor + margins[0], p95 <= floor + margins[1])

    steady = [(u >= 0.8, u >= 0.7), delay(STEADY)]
    recovered = [(rec <= RECOVERY[0], rec <= RECOVERY[1]), (u >= 0.7, u >= 0.6)]
    t = scenario_type(scenario)
    if t == "step-up":
        return grade(recovered if index == 1 else steady)
    if t == "step":
        if index == 1:
            return grade([delay(TRANSITION)])
        if index == 2:
            return grade(recovered)
        return grade(steady)
    if t == "drop":
        return grade([steady[0], delay(TRANSITION)] if index == 1 else steady)
    if t == "staircase":
        checks = [(u >= 0.8, u >= 0.6), delay(TRANSITION)]
        return grade(checks + recovered[:1] if rose else checks)
    if t == "reno":
        if index == 1:
            return grade([(u >= 0.3, u >= 0.15), delay(TRANSITION)])
        if index == 2:
            return grade(recovered)
        return grade(steady)
    if t == "loss":
        return grade([(u >= 0.8, u >= 0.6), delay(STEADY)])
    return grade(steady)


class Rater:
    """Rates the cells of matrix.load, with floors from its oracle runs."""

    def __init__(self, cells, rows):
        self.rows = rows
        self.floors = {}
        self.usable = {}
        for (s, ph, p), runs in cells.items():
            if p == ORACLE and runs:
                self.floors[(s, ph)] = statistics.median(r["p95"] for r in runs)
            if runs:
                self.usable[(s, ph)] = min(runs[0]["cap"], encoder_max(s))
        missing = list(dict.fromkeys(s for s, ph in rows if self.measured_floor(s, ph) is None))
        if missing:
            print(f"warning: no oracle runs, delay floor is the one-way delay + {FLOOR_FALLBACK} ms for: "
                  + " ".join(missing), file=sys.stderr)

    def measured_floor(self, scenario, phase):
        """Floor from the oracle runs, or None without any."""
        return self.floors.get((scenario, phase), self.floors.get((base_scenario(scenario), phase)))

    def floor(self, scenario, phase):
        f = self.measured_floor(scenario, phase)
        return f if f is not None else base_owd(scenario) + FLOOR_FALLBACK

    def cell(self, scenario, phase, runs):
        """Return (cell rating, [run ratings]), or (None, []) without runs."""
        if not runs:
            return None, []
        phases = [ph for s, ph in self.rows if s == scenario]
        i = phases.index(phase)
        f = self.floor(scenario, phase)
        rose = i > 0 and self.usable.get((scenario, phase), 0) > self.usable.get((scenario, phases[i - 1]), math.inf)
        ratings = [rate_run(scenario, i, r, f, rose) for r in runs]
        return statistics.median_low(ratings), ratings
