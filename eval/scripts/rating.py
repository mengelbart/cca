"""Rate matrix cells with the pass criteria of SCENARIOS.md.

Each run is rated per phase, the cell gets the median rating of its runs.
"""

import statistics

FAIL, MARGINAL, PASS = 0, 1, 2
NAMES = ["fail", "marginal", "pass"]

ENCODER_MAX = 1.5  # Mbit/s, syncodec default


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


def rate_run(scenario, index, v):
    """Rate one run of phase number index, v holds the analyze.py metrics."""
    usable = min(v["cap"], encoder_max(scenario))
    u = v["rx"] / usable
    p95 = v["p95"]
    owd = base_owd(scenario)
    steady = [(u >= 0.85, u >= 0.7), (p95 <= owd + 100, p95 <= owd + 250)]
    t = scenario_type(scenario)
    if t == "step":
        if index == 1:
            return grade([(p95 <= 300, p95 <= 600)])
        if index == 2:
            return grade([(u >= 0.8, u >= 0.6)])
        return grade(steady)
    if t == "staircase":
        return grade([(u >= 0.8, u >= 0.6), (p95 <= 300, p95 <= 600)])
    if t == "reno":
        if index == 1:
            return grade([(u >= 0.3, u >= 0.15), (p95 <= 400, True)])
        if index == 2:
            return grade([(u >= 0.8, u >= 0.6)])
        return grade(steady)
    if t == "loss":
        return grade([(u >= 0.8, u >= 0.6)])
    return grade(steady)


def phase_index(rows, scenario, phase):
    return [ph for s, ph in rows if s == scenario].index(phase)


def rate_cell(rows, scenario, phase, runs):
    """Return (cell rating, [run ratings]), or (None, []) without runs."""
    if not runs:
        return None, []
    i = phase_index(rows, scenario, phase)
    ratings = [rate_run(scenario, i, r) for r in runs]
    return statistics.median_low(ratings), ratings
