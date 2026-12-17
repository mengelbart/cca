#!/usr/bin/env bash
# Run all profiles and scenarios at the current commit and build the matrix.
# Usage: scripts/suite.sh [label]
# The label defaults to suite-<commit>, or suite-dirty-<commit> if tracked
# files of the cca tree have uncommitted changes. WebRTC and RoQ runs use
# encoder seeds 1-5. Writes out/<label>.matrix.md, the HTML report
# out/report-<label>/ and the commit and settings to out/<label>.info.
set -euo pipefail

root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
cd "$root"

commit=$(git rev-parse HEAD)
dirty=$(git -C .. status --porcelain --untracked-files=no)
if [ -n "$dirty" ]; then
	echo "warning: uncommitted changes in the cca tree, results do not match $commit" >&2
	default=suite-dirty-$(git rev-parse --short HEAD)
else
	default=suite-$(git rev-parse --short HEAD)
fi
label=${1:-$default}

mkdir -p out
{
	echo "commit $commit"
	[ -n "$dirty" ] && echo "dirty"
	echo "date $(date -u +%Y-%m-%dT%H:%M:%SZ)"
	echo "go $(go env GOVERSION)"
	echo "NETSIM_FB_INTERVAL=${NETSIM_FB_INTERVAL:-}"
	echo "NETSIM_RATE_SMOOTHING=${NETSIM_RATE_SMOOTHING:-}"
} > "out/$label.info"

scripts/run.sh "$label-webrtc" 5 TestWebRTC > "out/$label-webrtc.agg.txt"
scripts/run.sh "$label-roq" 5 TestRoQ > "out/$label-roq.agg.txt"

python3 -I scripts/matrix.py "out/$label" > "out/$label.matrix.md"
python3 scripts/report.py -t "$label" "out/$label"
echo "out/$label.matrix.md"
echo "out/report-$label/index.html"
