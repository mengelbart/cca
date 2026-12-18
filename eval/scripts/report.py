#!/usr/bin/env python3
"""Write a static HTML report of the results matrix.

Usage: scripts/report.py [-o DIR] [-t TITLE] PREFIX ...

PREFIX selects the run outputs of scripts/run.sh as in scripts/matrix.py.
DIR/index.html holds the matrix of scenario phases against profiles, coloured
by the rating of rating.py or by a selected metric. Each scenario links to DIR/s/<scenario>.html with the
received rate and frame delay over time of every run, read from the CSVs in
the run directories. DIR defaults to out/report-<basename of the first PREFIX>.
"""

import argparse
import collections
import csv
import html
import json
import math
import os
import re
import statistics

import matrix
import rating

METRICS = ["rating", "util", "p95", "p50", "max", "recovery", "lost", "incomplete", "undecodable", "freeze", "rx", "target"]
BUCKET = 0.1
SMOOTH = 5  # samples of the received rate in its moving mean


def slug(name):
    return re.sub(r"[^A-Za-z0-9.=-]+", "_", name)


def test_name(profile, scenario):
    if profile.startswith("cc="):
        cc, mode = profile.split("/", 1)
        return f"TestRoQ_{cc}_{mode}_{scenario}"
    return f"TestWebRTC_{profile}_{scenario}"


def read_csv(path):
    if not os.path.exists(path):
        return []
    with open(path) as f:
        return list(csv.DictReader(f))


def series(run_dir, test):
    """Return rate and bucketed maximum frame delay of one run, or None."""
    base = os.path.join(run_dir, test)
    bitrate = read_csv(base + "_bitrate.csv")
    if not bitrate:
        return None
    rx = [float(r["received_bps"]) / 1e6 for r in bitrate]
    rate = [[round(float(r["time_s"]), 2), round(statistics.mean(rx[max(0, i - SMOOTH + 1): i + 1]), 3),
             round(float(r["target_bps"]) / 1e6, 3)] for i, r in enumerate(bitrate)]
    buckets = collections.defaultdict(float)
    lost = []
    for r in read_csv(base + "_frames.csv"):
        t = float(r["sent_s"])
        if r["delay_ms"] in ("", "NaN"):
            lost.append(round(t, 2))
            continue
        b = int(t / BUCKET)
        buckets[b] = max(buckets[b], float(r["delay_ms"]))
    delay = [[round(b * BUCKET, 2), round(v, 1)] for b, v in sorted(buckets.items())]
    return {"rate": rate, "delay": delay, "lost": lost}


def capacity(run_dir, test, end):
    rows = read_csv(os.path.join(run_dir, test + "_link.csv"))
    pts = [[float(r["time_s"]), float(r["capacity_bps"]) / 1e6] for r in rows]
    if pts and pts[-1][0] < end:
        pts.append([end, pts[-1][1]])
    return pts


def description(run_dir, test):
    path = os.path.join(run_dir, test + "_desc.txt")
    if not os.path.exists(path):
        return ""
    with open(path) as f:
        return f.read().strip()


def json_value(v):
    """Return v for JSON, with NaN as null and infinity as "inf"."""
    if isinstance(v, float) and math.isnan(v):
        return None
    if v == math.inf:
        return "inf"
    return v


def group(profile):
    if profile.startswith("cc="):
        return "RoQ " + profile[3:].split("/")[0]
    return "WebRTC " + profile.split("-")[0]


STYLE = """
:root {
  color-scheme: light;
  --page: #f9f9f9; --surface: #ffffff; --ink: #191919; --ink2: #666666;
  --grid: #e7e7e7; --axis: #c2c2c2; --border: rgba(11,11,11,0.10);
  --rate: #257de0; --target: #6a4ce2; --delay: #f47230; --cap: #191919; --lost: #ec4647;
}
@media (prefers-color-scheme: dark) {
  :root {
    color-scheme: dark;
    --page: #0b0b0b; --surface: #191919; --ink: #efefef; --ink2: #9c9c9c;
    --grid: #303030; --axis: #474747; --border: rgba(255,255,255,0.10);
    --rate: #338ced; --target: #9887ef; --delay: #e76624; --cap: #efefef; --lost: #eb6263;
  }
}
* { box-sizing: border-box; }
body { margin: 0; padding: 24px; background: var(--page); color: var(--ink);
  font: 13px/1.45 system-ui, -apple-system, "Segoe UI", sans-serif; }
h1 { font-size: 20px; margin: 0 0 4px; }
h2 { font-size: 15px; margin: 0 0 8px; }
p.sub { color: var(--ink2); margin: 0 0 16px; }
a { color: inherit; }
.bar { display: flex; flex-wrap: wrap; gap: 8px 16px; align-items: center; margin-bottom: 16px; }
.bar label { display: inline-flex; gap: 4px; align-items: center; color: var(--ink2); }
.bar select, .bar button { font: inherit; color: var(--ink); background: var(--surface);
  border: 1px solid var(--border); border-radius: 6px; padding: 3px 8px; }
.bar button { cursor: pointer; }
.chips { display: flex; flex-wrap: wrap; gap: 6px; }
.chip { display: inline-flex; gap: 4px; align-items: center; padding: 2px 8px; border-radius: 999px;
  border: 1px solid var(--border); background: var(--surface); color: var(--ink); cursor: pointer; }
.wrap { overflow: auto; max-height: calc(100vh - 170px); background: var(--surface);
  border: 1px solid var(--border); border-radius: 8px; }
table { border-collapse: separate; border-spacing: 0; font-variant-numeric: tabular-nums; }
th, td { padding: 4px 8px; white-space: nowrap; border-bottom: 1px solid var(--grid); }
thead th { position: sticky; top: 0; background: var(--surface); z-index: 2; text-align: center;
  font-weight: 600; vertical-align: bottom; }
thead tr:first-child th { border-bottom: none; color: var(--ink2); font-weight: 500; }
thead tr:nth-child(2) th { top: 25px; }
th.scen, td.scen { position: sticky; left: 0; background: var(--surface); z-index: 1; text-align: left; }
td.scen { white-space: normal; min-width: 220px; max-width: 280px; vertical-align: top; }
td.scen a { white-space: nowrap; }
.desc { color: var(--ink2); font-size: 11px; line-height: 1.3; }
thead th.scen { z-index: 3; }
td.phase { color: var(--ink2); text-align: right; }
td.v { text-align: center; min-width: 64px; border-left: 2px solid var(--surface); cursor: pointer; }
td.v a { text-decoration: none; display: block; }
td.na { color: var(--ink2); }
.legend { display: inline-flex; align-items: center; gap: 6px; color: var(--ink2); }
.legend .ramp { width: 160px; height: 10px; border-radius: 3px; }
#tip { position: fixed; pointer-events: none; background: var(--surface); color: var(--ink);
  border: 1px solid var(--border); border-radius: 6px; padding: 6px 8px; box-shadow: 0 2px 8px rgba(0,0,0,.15);
  font-size: 12px; display: none; z-index: 10; white-space: pre; font-variant-numeric: tabular-nums; }
.grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(420px, 1fr)); gap: 12px; }
.panel { background: var(--surface); border: 1px solid var(--border); border-radius: 8px; padding: 10px 12px; }
.panel h2 { display: flex; justify-content: space-between; gap: 8px; }
.panel h2 span { color: var(--ink2); font-weight: 400; }
.panel svg { display: block; width: 100%; height: auto; overflow: visible; }
svg text { fill: var(--ink2); font-size: 10px; }
.key { display: flex; gap: 14px; color: var(--ink2); margin-bottom: 12px; flex-wrap: wrap; }
.key i { display: inline-block; width: 14px; height: 2px; vertical-align: middle; margin-right: 4px; }
"""

INDEX_JS = r"""
const D = JSON.parse(document.getElementById('data').textContent, (k, v) => v === 'inf' ? Infinity : v);
const RAMP_LIGHT = ['#cce3fd','#b6d5f8','#9dc8f7','#84b9f3','#6aabf1','#519ced','#338ced','#257de0','#2370cd','#1b64be','#1757ac','#0f4a96','#0e3d7e'];
const RAMP_DARK = ['#0e3d7e','#0f4a96','#1757ac','#1b64be','#2370cd','#257de0','#338ced','#519ced','#6aabf1','#84b9f3'];
const dark = matchMedia('(prefers-color-scheme: dark)');
const LOG = new Set(['p50','p95','max']);
const DEC = {util: 2, rx: 2, target: 2, recovery: 1};
const RATING = ['fail', 'marginal', 'pass'];
const RATING_LIGHT = [['#f6c1c1', '#0b0b0b'], ['#fbe3b0', '#0b0b0b'], ['#cdebd6', '#0b0b0b']];
const RATING_DARK = [['#6b2626', '#ffffff'], ['#5e4712', '#ffffff'], ['#1f5236', '#ffffff']];
const fmt = (m, v) => v == null || isNaN(v) ? '–' : v === Infinity ? 'never' : v.toFixed(DEC[m] ?? 0);
const median = a => { const s = [...a].sort((x, y) => x - y), n = s.length; return n % 2 ? s[(n-1)/2] : (s[n/2-1] + s[n/2]) / 2; };
const metricSel = document.getElementById('metric');
const statSel = document.getElementById('stat');
const q = new URLSearchParams(location.search);
const shown = new Set(q.has('p') ? q.getAll('p').filter(p => D.profiles.includes(p)) : D.profiles);
if ([...metricSel.options].some(o => o.value === q.get('m'))) metricSel.value = q.get('m');
if ([...statSel.options].some(o => o.value === q.get('stat'))) statSel.value = q.get('stat');

// View state as a query string, shared with the scenario pages.
function state() {
  const s = new URLSearchParams({m: metricSel.value, stat: statSel.value});
  const ps = D.profiles.filter(p => shown.has(p));
  ps.forEach(p => s.append('p', p));
  if (!ps.length) s.append('p', '');
  return s.toString();
}

function chips() {
  const box = document.getElementById('profiles');
  box.innerHTML = '';
  for (const g of D.groups) {
    const ps = D.profiles.filter(p => D.group[p] === g);
    const n = ps.filter(p => shown.has(p)).length;
    const c = document.createElement('label');
    c.className = 'chip';
    c.innerHTML = `<input type=checkbox ${n === ps.length ? 'checked' : ''}> ${g}`;
    const i = c.querySelector('input');
    i.indeterminate = n > 0 && n < ps.length;
    i.onchange = e => { ps.forEach(p => e.target.checked ? shown.add(p) : shown.delete(p)); chips(); render(); };
    box.appendChild(c);
  }
}

function scale(m, vals) {
  const v = vals.filter(x => x != null && isFinite(x) && (!LOG.has(m) || x > 0));
  if (!v.length) return () => 0;
  let lo = Math.min(...v), hi = Math.max(...v);
  if (m === 'util') { lo = 0; hi = Math.max(1, hi); }
  if (LOG.has(m)) { lo = Math.log(lo); hi = Math.log(hi); }
  return x => { const y = LOG.has(m) ? Math.log(Math.max(x, 1e-9)) : x; return hi > lo ? Math.min(1, Math.max(0, (y - lo) / (hi - lo))) : 0.5; };
}

function color(f) {
  const r = dark.matches ? RAMP_DARK : RAMP_LIGHT;
  const i = Math.round(f * (r.length - 1));
  const lightText = dark.matches ? i < 6 : i >= 7;
  return [r[i], lightText ? '#ffffff' : '#0b0b0b'];
}

function render() {
  const m = metricSel.value, stat = statSel.value;
  const ps = D.profiles.filter(p => shown.has(p));
  const qs = state();
  try { history.replaceState(null, '', '?' + qs); } catch (e) {}
  const value = runs => runs && runs.length ? median(runs.map(r => r[m])) : null;
  const sc = m === 'rating' ? null : scale(m, D.rows.flatMap(([s, ph]) => ps.map(p => value(D.cells[s + '|' + ph + '|' + p]))));
  const groups = [];
  for (const p of ps) { const g = D.group[p]; if (groups.length && groups.at(-1)[0] === g) groups.at(-1)[1]++; else groups.push([g, 1]); }
  let h = '<thead><tr><th class=scen></th><th></th>' + groups.map(([g, n]) => `<th colspan=${n}>${g}</th>`).join('') + '</tr>';
  h += '<tr><th class=scen>scenario</th><th>phase</th>' + ps.map(p => `<th>${p.replace(/^cc=\w+\//, '').replace(/^(gcc|copa|bwe|legacy)-/, '')}</th>`).join('') + '</tr></thead><tbody>';
  let prev = null;
  for (const [s, ph] of D.rows) {
    const first = s !== prev; prev = s;
    h += `<tr><td class=scen>${first ? `<a href="s/${D.slug[s]}.html?${qs}">${s}</a>${D.desc[s] ? `<div class=desc>${D.desc[s]}</div>` : ''}` : ''}</td><td class=phase>${ph}</td>`;
    for (const p of ps) {
      const runs = D.cells[s + '|' + ph + '|' + p];
      if (m === 'rating') {
        const r = D.rating[s + '|' + ph + '|' + p];
        if (r == null) { h += '<td class="v na">–</td>'; continue; }
        const [bg, fg] = (dark.matches ? RATING_DARK : RATING_LIGHT)[r];
        h += `<td class=v style="background:${bg};color:${fg}" data-k="${s}|${ph}|${p}"><a href="s/${D.slug[s]}.html?${qs}#${encodeURIComponent(p)}">${RATING[r]}</a></td>`;
        continue;
      }
      const v = value(runs);
      if (v == null || isNaN(v)) { h += '<td class="v na">–</td>'; continue; }
      const [bg, fg] = color(sc(v));
      let txt = fmt(m, v);
      if (stat === 'range') {
        const vs = runs.map(r => r[m]); const lo = fmt(m, Math.min(...vs)), hi = fmt(m, Math.max(...vs));
        txt = lo === hi ? lo : `${lo}–${hi}`;
      }
      h += `<td class=v style="background:${bg};color:${fg}" data-k="${s}|${ph}|${p}"><a href="s/${D.slug[s]}.html?${qs}#${encodeURIComponent(p)}">${txt}</a></td>`;
    }
    h += '</tr>';
  }
  document.getElementById('m').innerHTML = h + '</tbody>';
  document.getElementById('legend').style.display = m === 'rating' ? 'none' : '';
  const lo = [...document.querySelectorAll('#legend .ramp')][0];
  const r = dark.matches ? RAMP_DARK : RAMP_LIGHT;
  lo.style.background = `linear-gradient(to right, ${r.join(',')})`;
  document.getElementById('lmin').textContent = 'low';
  document.getElementById('lmax').textContent = 'high' + (LOG.has(m) ? ' (log scale)' : '');
}

const tip = document.getElementById('tip');
document.getElementById('m').addEventListener('mousemove', e => {
  const td = e.target.closest('td.v[data-k]');
  if (!td) { tip.style.display = 'none'; return; }
  const [s, ph, p] = td.dataset.k.split('|');
  const runs = D.cells[td.dataset.k];
  const lines = [`${p}  ${s}  ${ph}`, ''];
  const rr = D.runRating[td.dataset.k];
  if (rr) lines.push(`${'rating'.padEnd(10)} ${rr.map(r => RATING[r]).join(' / ')}`);
  for (const m of ['util','rx','p50','p95','max','recovery','lost','incomplete','undecodable','freeze','cross']) {
    const vs = runs.map(r => r[m]).filter(v => v != null);
    if (vs.length) lines.push(`${m.padEnd(10)} ${vs.map(v => fmt(m, v)).join(' / ')}`);
  }
  tip.textContent = lines.join('\n');
  tip.style.display = 'block';
  const x = Math.min(e.clientX + 14, innerWidth - tip.offsetWidth - 8);
  const y = e.clientY + 14 + tip.offsetHeight > innerHeight ? e.clientY - tip.offsetHeight - 10 : e.clientY + 14;
  tip.style.left = x + 'px'; tip.style.top = y + 'px';
});
document.getElementById('m').addEventListener('mouseleave', () => tip.style.display = 'none');
metricSel.onchange = statSel.onchange = render;
document.getElementById('all').onclick = () => { D.profiles.forEach(p => shown.add(p)); chips(); render(); };
document.getElementById('targets').onclick = () => { shown.clear(); D.profiles.filter(p => D.targets.some(t => p.startsWith(t))).forEach(p => shown.add(p)); chips(); render(); };
dark.addEventListener('change', render);
chips(); render();
"""

SCENARIO_JS = r"""
const D = JSON.parse(document.getElementById('data').textContent);
const W = 420, H = 140, L = 40, R = 8, T = 16, B = 18;
const tip = document.getElementById('tip');
const css = n => getComputedStyle(document.documentElement).getPropertyValue(n).trim();
const ns = 'http://www.w3.org/2000/svg';
const el = (tag, attrs, parent) => { const e = document.createElementNS(ns, tag); for (const k in attrs) e.setAttribute(k, attrs[k]); parent && parent.appendChild(e); return e; };
const ticks = (max, n) => { const raw = max / n, p = 10 ** Math.floor(Math.log10(raw)), s = [1, 2, 5, 10].map(m => m * p).find(m => m >= raw); const out = []; for (let v = 0; v <= max + 1e-9; v += s) out.push(+v.toFixed(6)); return out; };

function chart(parent, title, unit, ymax, draw, hover) {
  const svg = el('svg', {viewBox: `0 0 ${W} ${H}`}, parent);
  const x = t => L + (t / D.end) * (W - L - R);
  const y = v => T + (1 - Math.min(v, ymax) / ymax) * (H - T - B);
  for (const v of ticks(ymax, 3)) {
    el('line', {x1: L, x2: W - R, y1: y(v), y2: y(v), stroke: css('--grid'), 'stroke-width': 1}, svg);
    el('text', {x: L - 4, y: y(v) + 3, 'text-anchor': 'end'}, svg).textContent = v;
  }
  for (const t of ticks(D.end, 5)) el('text', {x: x(t), y: H - 4, 'text-anchor': 'middle'}, svg).textContent = t + 's';
  el('line', {x1: L, x2: W - R, y1: y(0), y2: y(0), stroke: css('--axis')}, svg);
  el('text', {x: L + 4, y: T + 8}, svg).textContent = unit;
  draw(svg, x, y);
  const cross = el('line', {y1: T, y2: H - B, stroke: css('--axis'), visibility: 'hidden'}, svg);
  const hit = el('rect', {x: L, y: T, width: W - L - R, height: H - T - B, fill: 'transparent'}, svg);
  hit.addEventListener('mousemove', e => {
    const box = svg.getBoundingClientRect();
    const px = (e.clientX - box.left) / box.width * W;
    const t = Math.max(0, Math.min(D.end, (px - L) / (W - L - R) * D.end));
    cross.setAttribute('x1', x(t)); cross.setAttribute('x2', x(t)); cross.setAttribute('visibility', 'visible');
    tip.textContent = `t = ${t.toFixed(1)} s\n` + hover(t);
    tip.style.display = 'block';
    tip.style.left = Math.min(e.clientX + 14, innerWidth - tip.offsetWidth - 8) + 'px';
    tip.style.top = (e.clientY + 14) + 'px';
  });
  hit.addEventListener('mouseleave', () => { cross.setAttribute('visibility', 'hidden'); tip.style.display = 'none'; });
}

const at = (pts, t) => { let lo = 0, hi = pts.length - 1; if (hi < 0) return null; while (lo < hi) { const m = (lo + hi + 1) >> 1; if (pts[m][0] <= t) lo = m; else hi = m - 1; } return pts[lo]; };
const path = (pts, x, y, i) => pts.map((p, k) => (k ? 'L' : 'M') + x(p[0]).toFixed(1) + ' ' + y(p[i]).toFixed(1)).join('');
const stepPath = (pts, x, y) => pts.map((p, k) => (k ? `H${x(p[0]).toFixed(1)}V` : `M${x(p[0]).toFixed(1)} `) + y(p[1]).toFixed(1)).join('');

function render() {
  const grid = document.getElementById('grid');
  grid.innerHTML = '';
  const show = new Set([...document.querySelectorAll('#profiles input:checked')].map(i => i.value));
  for (const p of D.profiles.filter(p => show.has(p))) {
    const runs = D.runs[p];
    const panel = document.createElement('div');
    panel.className = 'panel'; panel.id = p;
    panel.innerHTML = `<h2>${p}<span>${runs.length} run${runs.length > 1 ? 's' : ''}</span></h2>`;
    grid.appendChild(panel);
    const op = runs.length > 1 ? 0.55 : 1;
    chart(panel, 'rate', 'Mbit/s', D.rateMax, (svg, x, y) => {
      if (D.cap.length) el('path', {d: stepPath(D.cap, x, y), fill: 'none', stroke: css('--cap'), 'stroke-width': 1.5, 'stroke-dasharray': '4 3'}, svg);
      for (const r of runs) el('path', {d: path(r.rate, x, y, 1), fill: 'none', stroke: css('--rate'), 'stroke-width': 1.5, 'stroke-opacity': op}, svg);
    }, t => {
      const c = at(D.cap, t);
      return (c ? `capacity  ${c[1].toFixed(2)}\n` : '') + runs.map((r, i) => { const v = at(r.rate, t); return `run ${i + 1}  rx ${v ? v[1].toFixed(2) : '–'}  target ${v ? v[2].toFixed(2) : '–'}`; }).join('\n');
    });
    chart(panel, 'delay', 'ms', D.delayMax, (svg, x, y) => {
      for (const r of runs) {
        el('path', {d: path(r.delay, x, y, 1), fill: 'none', stroke: css('--delay'), 'stroke-width': 1.5, 'stroke-opacity': op}, svg);
        for (const t of r.lost) el('line', {x1: x(t), x2: x(t), y1: y(0), y2: y(0) + 5, stroke: css('--lost'), 'stroke-width': 1}, svg);
      }
    }, t => runs.map((r, i) => { const v = at(r.delay, t); return `run ${i + 1}  max frame delay ${v && Math.abs(v[0] - t) < 0.2 ? v[1].toFixed(0) + ' ms' : '–'}`; }).join('\n'));
  }
  const s = new URLSearchParams(q);
  s.delete('p');
  shown.forEach(p => s.append('p', p));
  if (!shown.size) s.append('p', '');
  try { history.replaceState(null, '', '?' + s + location.hash); } catch (e) {}
  document.getElementById('back').href = '../index.html?' + s;
}

// Profile selection shared with the matrix, which may include profiles without runs here.
const q = new URLSearchParams(location.search);
const shown = new Set(q.has('p') ? q.getAll('p').filter(Boolean) : D.profiles);
const box = document.getElementById('profiles');
for (const p of D.profiles) {
  const c = document.createElement('label');
  c.className = 'chip';
  c.innerHTML = `<input type=checkbox value="${p}" ${shown.has(p) ? 'checked' : ''}> ${p}`;
  c.querySelector('input').onchange = e => { e.target.checked ? shown.add(p) : shown.delete(p); render(); };
  box.appendChild(c);
}
matchMedia('(prefers-color-scheme: dark)').addEventListener('change', render);
render();
if (location.hash) { const e = document.getElementById(decodeURIComponent(location.hash.slice(1))); e && e.scrollIntoView(); }
"""


def page(title, body, data, script):
    return f"""<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{html.escape(title)}</title>
<style>{STYLE}</style>
</head>
<body>
{body}
<div id="tip"></div>
<script id="data" type="application/json">{json.dumps(data, separators=(",", ":")).replace("</", "<\\/")}</script>
<script>{script}</script>
</body>
</html>
"""


TARGETS = ["gcc-", "cc=copa/"]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("prefix", nargs="+")
    ap.add_argument("-o", "--out")
    ap.add_argument("-t", "--title")
    args = ap.parse_args()

    paths = matrix.find_runs(args.prefix)
    if not paths:
        ap.error("no run outputs match " + " ".join(args.prefix))
    cells, rows, profiles = matrix.load(paths)
    out = args.out or os.path.join(os.path.dirname(args.prefix[0]) or ".", "report-" + os.path.basename(args.prefix[0]))
    title = args.title or os.path.basename(args.prefix[0])
    os.makedirs(os.path.join(out, "s"), exist_ok=True)

    scenarios = list(dict.fromkeys(s for s, _ in rows))
    # Run directories per profile, in the order of their run outputs.
    run_dirs = collections.defaultdict(list)
    for (s, ph, p), runs in cells.items():
        for r in runs:
            d = r["run"][: -len(".txt")]
            if d not in run_dirs[(s, p)]:
                run_dirs[(s, p)].append(d)

    desc = {s: next((t for p in profiles for d in run_dirs.get((s, p), []) if (t := description(d, test_name(p, s)))), "")
            for s in scenarios}
    groups = list(dict.fromkeys(group(p) for p in profiles))
    data = {
        "rows": rows,
        "profiles": profiles,
        "groups": groups,
        "group": {p: group(p) for p in profiles},
        "targets": TARGETS,
        "slug": {s: slug(s) for s in scenarios},
        "desc": desc,
        "cells": {f"{s}|{ph}|{p}": [{k: json_value(v)
                                     for k, v in r.items() if k != "run"} for r in runs]
                  for (s, ph, p), runs in cells.items()},
        "rating": {}, "runRating": {},
    }
    rater = rating.Rater(cells, rows)
    for (s, ph, p), runs in cells.items():
        r, rr = rater.cell(s, ph, runs)
        data["rating"][f"{s}|{ph}|{p}"] = r
        data["runRating"][f"{s}|{ph}|{p}"] = rr
    opts = "".join(f'<option value="{m}">{m}</option>' for m in METRICS)
    body = f"""<h1>{html.escape(title)}</h1>
<p class="sub">{len(scenarios)} scenarios, {len(profiles)} profiles, {len(paths)} run outputs. Cells show the median rating or the median metric over runs, hover for every run, click for the time series. Ratings follow the pass criteria in the eval README. util = received rate / capacity, delays in ms, lost = frames never received.</p>
<div class="bar">
  <label>metric <select id="metric">{opts}</select></label>
  <label>cell <select id="stat"><option value="median">median</option><option value="range">range</option></select></label>
  <span class="legend" id="legend"><span id="lmin"></span><span class="ramp"></span><span id="lmax"></span></span>
  <button id="targets">target profiles</button><button id="all">all profiles</button>
  <div class="chips" id="profiles"></div>
</div>
<div class="wrap"><table id="m"></table></div>"""
    with open(os.path.join(out, "index.html"), "w") as f:
        f.write(page(title, body, data, INDEX_JS))

    for s in scenarios:
        runs, cap, end = {}, [], 0.0
        for p in profiles:
            got = []
            for d in run_dirs.get((s, p), []):
                r = series(d, test_name(p, s))
                if r:
                    got.append(r)
                    end = max(end, r["rate"][-1][0] if r["rate"] else 0)
                    if not cap:
                        cap = (d, test_name(p, s))
            if got:
                runs[p] = got
        cap = capacity(cap[0], cap[1], end) if cap else []
        rate_max = max([c[1] for c in cap] + [v[1] for rs in runs.values() for r in rs for v in r["rate"]] + [0.1]) * 1.1
        delays = sorted(v[1] for rs in runs.values() for r in rs for v in r["delay"])
        delay_max = (delays[-1] if delays else 100) * 1.05
        sdata = {"profiles": list(runs), "runs": runs, "cap": cap, "end": end, "rateMax": round(rate_max, 3),
                 "delayMax": round(delay_max, 1)}
        phases = ", ".join(ph for sc, ph in rows if sc == s)
        body = f"""<p class="sub"><a id="back" href="../index.html">← matrix</a></p>
<h1>{html.escape(s)}</h1>
<p class="sub">{html.escape(desc[s])}</p>
<p class="sub">Phases {html.escape(phases)}. Lines are runs. The received rate is a moving mean over the last {SMOOTH * 100} ms. Delay is the maximum frame delay per {int(BUCKET * 1000)} ms of send time, red ticks mark lost frames.</p>
<div class="key"><span><i style="background:var(--cap)"></i>capacity</span><span><i style="background:var(--rate)"></i>received rate</span><span><i style="background:var(--delay)"></i>frame delay</span><span><i style="background:var(--lost)"></i>lost frame</span></div>
<div class="bar"><div class="chips" id="profiles"></div></div>
<div class="grid" id="grid"></div>"""
        with open(os.path.join(out, "s", slug(s) + ".html"), "w") as f:
            f.write(page(s, body, sdata, SCENARIO_JS))
    print(os.path.join(out, "index.html"))


if __name__ == "__main__":
    main()
