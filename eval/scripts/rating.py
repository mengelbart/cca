"""Rate matrix cells with the pass criteria of SCENARIOS.md.

Each run is rated per phase, the cell gets the median rating of its runs.
Delay limits are margins over the delay floor, the median p95 of the oracle
profile in the same scenario phase.
"""

import statistics

FAIL, MARGINAL, PASS = 0, 1, 2
NAMES = ["fail", "marginal", "pass"]

ENCODER_MAX = 1.5  # Mbit/s, syncodec default
ORACLE = "oracle"
FLOOR_FALLBACK = 50  # ms above the forward OWD, close to the oracle p95

# p95 margins over the floor in ms for (pass, marginal).
STEADY = (100, 300)
TRANSITION = (250, 550)


def scenario_type(scenario):
    for t in ("step", "staircase", "reno", "loss"):
        if scenario.startswith(t):
            return t
    return "steady"


def encoder_max(scenario):
    return 15.0 if "rate=10Mbps" in scenario else ENCODER_MAX


def base_owd(scenario):
    """Forward one-way delay of the path in ms."""
    if "rtt=1ms" in scenario:
        return 0.5
    if scenario.startswith("staircase"):
        return 100.0 if "forwardOWD=100ms" in scenario else 50.0
    if scenario.startswith("loss"):
        return 10.0
    return 20.0


def grade(checks):
    """Rate a list of (pass, marginal) conditions, all must hold."""
    if all(p for p, _ in checks):
        return PASS
    if all(m for _, m in checks):
        return MARGINAL
    return FAIL


def rate_run(scenario, index, v, floor):
    """Rate one run of phase number index, v holds the analyze.py metrics."""
    usable = min(v["cap"], encoder_max(scenario))
    u = v["rx"] / usable
    p95 = v["p95"]

    def delay(margins):
        return (p95 <= floor + margins[0], p95 <= floor + margins[1])

    steady = [(u >= 0.8, u >= 0.7), delay(STEADY)]
    t = scenario_type(scenario)
    if t == "step":
        if index == 1:
            return grade([delay(TRANSITION)])
        if index == 2:
            return grade([(u >= 0.8, u >= 0.6)])
        return grade(steady)
    if t == "staircase":
        return grade([(u >= 0.8, u >= 0.6), delay(TRANSITION)])
    if t == "reno":
        if index == 1:
            return grade([(u >= 0.3, u >= 0.15), delay(TRANSITION)])
        if index == 2:
            return grade([(u >= 0.8, u >= 0.6)])
        return grade(steady)
    if t == "loss":
        return grade([(u >= 0.8, u >= 0.6), delay(STEADY)])
    return grade(steady)


class Rater:
    """Rates the cells of matrix.load, with floors from its oracle runs."""

    def __init__(self, cells, rows):
        self.rows = rows
        self.floors = {}
        for (s, ph, p), runs in cells.items():
            if p == ORACLE and runs:
                self.floors[(s, ph)] = statistics.median(r["p95"] for r in runs)

    def floor(self, scenario, phase):
        f = self.floors.get((scenario, phase))
        return f if f is not None else base_owd(scenario) + FLOOR_FALLBACK

    def cell(self, scenario, phase, runs):
        """Return (cell rating, [run ratings]), or (None, []) without runs."""
        if not runs:
            return None, []
        i = [ph for s, ph in self.rows if s == scenario].index(phase)
        f = self.floor(scenario, phase)
        ratings = [rate_run(scenario, i, r, f) for r in runs]
        return statistics.median_low(ratings), ratings
