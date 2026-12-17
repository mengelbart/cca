#!/usr/bin/env bash
# Run the media simulations with n encoder seeds and aggregate the results.
# Usage: scripts/run.sh <label> [n] [go test -run pattern]
# The pattern defaults to TestWebRTC, use e.g. TestRoQ/cc=copa/datagram/ for RoQ.
# Run i uses encoder seed i. NETSIM_FB_INTERVAL and NETSIM_RATE_SMOOTHING
# are passed through to the tests.
# Results go to out/<label>-run<i>/ and out/<label>-run<i>.txt.
set -euo pipefail

label=$1
n=${2:-5}
pattern=${3:-TestWebRTC}
root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
cd "$root"

runs=()
for i in $(seq 1 "$n"); do
	dst=out/$label-run$i
	rm -rf "$dst"
	mkdir -p "$dst"
	NETSIM_SEED=$i NETSIM_OUT=$root/$dst go test -count=1 -timeout 60m . -run "$pattern" > "$dst.log" 2>&1 || { tail -20 "$dst.log"; exit 1; }
	python3 -I scripts/analyze.py "$dst" > "$dst.txt"
	runs+=("$dst.txt")
done
python3 -I scripts/aggregate.py "${runs[@]}"
