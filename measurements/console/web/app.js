'use strict';

// UMC Demo Console: the settings page edits pcfcfg.yaml before a demo, the live page follows the
// latest run (read only). Data from the server is inserted with textContent only.

const MiB = 1048576;
const $ = (id) => document.getElementById(id);
const fmtInt = (n) => Number(n).toLocaleString('en-US');
const fmtMiB = (bytes) => (bytes / MiB).toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 }) + ' MiB';
const fmtSeconds = (s) => (s < 10 ? s.toFixed(1) : s.toFixed(0));

function fmtKbps(kbps) {
  if (kbps >= 1000 && kbps % 1000 === 0) return fmtInt(kbps / 1000) + ' Mbps';
  return fmtInt(kbps) + ' kbps';
}

function el(tag, attrs, ...children) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(attrs || {})) {
    if (key === 'class') node.className = value;
    else if (key === 'text') node.textContent = value;
    else node.setAttribute(key, value);
  }
  for (const child of children) node.append(child);
  return node;
}

const SVG = 'http://www.w3.org/2000/svg';
function svg(tag, attrs, text) {
  const node = document.createElementNS(SVG, tag);
  for (const [key, value] of Object.entries(attrs || {})) node.setAttribute(key, value);
  if (text !== undefined) node.textContent = text;
  return node;
}

async function api(method, path, body) {
  const options = { method, headers: {} };
  if (body !== undefined) {
    options.headers['Content-Type'] = 'application/json';
    options.body = JSON.stringify(body);
  }
  const response = await fetch(path, options);
  let data = null;
  try { data = await response.json(); } catch (_) { data = { error: response.statusText }; }
  return { status: response.status, data };
}

// ---------- Tabs ----------

const tabs = [$('tab-settings'), $('tab-live')];
function selectTab(tab) {
  for (const t of tabs) {
    const selected = t === tab;
    t.setAttribute('aria-selected', String(selected));
    t.tabIndex = selected ? 0 : -1;
    $(t.getAttribute('aria-controls')).hidden = !selected;
  }
  if (tab.id === 'tab-live') {
    location.hash = 'live';
    renderLive();
  } else {
    history.replaceState(null, '', location.pathname);
  }
}
for (const tab of tabs) {
  tab.addEventListener('click', () => selectTab(tab));
  tab.addEventListener('keydown', (event) => {
    if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
    const next = tabs[(tabs.indexOf(tab) + 1) % tabs.length];
    selectTab(next);
    next.focus();
  });
}

// ---------- Settings ----------

const settings = { rules: [], running: false, hasErrors: true, checkTimer: 0, checkSeq: 0, loaded: false };

function limitBytes() {
  const mib = Number($('limit-mib').value);
  if (!($('limit-mib').value.trim()) || !Number.isFinite(mib)) return 0;
  return Math.round(mib * MiB);
}

function renderLimit() {
  const bytes = limitBytes();
  $('limit-bytes').textContent = bytes > 0 ? fmtInt(bytes) + ' bytes' : '—';
}

function renderRules() {
  const body = $('rules-table').tBodies[0];
  body.replaceChildren();
  settings.rules.forEach((rule, index) => {
    const percent = el('input', { type: 'number', min: '0', max: '100', step: '1', class: 'percent', 'aria-label': 'Remaining percentage' });
    percent.value = String(rule.remainingPercent);
    const ul = el('input', { type: 'text', 'aria-label': 'UL rate', placeholder: '10 Mbps', spellcheck: 'false' });
    ul.value = rule.uplink;
    const dl = el('input', { type: 'text', 'aria-label': 'DL rate', placeholder: '10 Mbps', spellcheck: 'false' });
    dl.value = rule.downlink;
    percent.addEventListener('input', () => { rule.remainingPercent = percent.value === '' ? -1 : Number(percent.value); scheduleCheck(); });
    ul.addEventListener('input', () => { rule.uplink = ul.value; scheduleCheck(); });
    dl.addEventListener('input', () => { rule.downlink = dl.value; scheduleCheck(); });
    const remove = el('button', { type: 'button', class: 'icon', 'aria-label': 'Delete this rule', title: 'Delete this rule', text: '✕' });
    remove.addEventListener('click', () => {
      settings.rules.splice(index, 1);
      renderRules();
      scheduleCheck();
    });
    body.append(el('tr', {}, el('td', {}, percent), el('td', {}, ul), el('td', {}, dl), el('td', {}, remove)));
  });
}

$('add-rule').addEventListener('click', () => {
  const used = new Set(settings.rules.map((r) => r.remainingPercent));
  let percent = 25;
  while (used.has(percent) && percent > 0) percent -= 5;
  settings.rules.push({ remainingPercent: percent, uplink: '5 Mbps', downlink: '5 Mbps' });
  renderRules();
  scheduleCheck();
  const inputs = $('rules-table').tBodies[0].querySelectorAll('input.percent');
  inputs[inputs.length - 1].focus();
});

$('limit-mib').addEventListener('input', () => { renderLimit(); scheduleCheck(); });

function request() {
  return {
    limitBytes: limitBytes(),
    rules: settings.rules.map((r) => ({ remainingPercent: r.remainingPercent, uplink: r.uplink, downlink: r.downlink })),
  };
}

// Marks percentages the PCF would refuse: repeated, or not in 0..100.
function markPercentages() {
  const inputs = [...$('rules-table').tBodies[0].querySelectorAll('input.percent')];
  const counts = new Map();
  for (const rule of settings.rules) counts.set(rule.remainingPercent, (counts.get(rule.remainingPercent) || 0) + 1);
  settings.rules.forEach((rule, i) => {
    const p = rule.remainingPercent;
    const bad = !Number.isInteger(p) || p < 0 || p > 100 || counts.get(p) > 1;
    inputs[i].setAttribute('aria-invalid', String(bad));
  });
}

function scheduleCheck() {
  markPercentages();
  clearTimeout(settings.checkTimer);
  settings.checkTimer = setTimeout(runCheck, 250);
  $('save').disabled = true;
}

async function runCheck() {
  const seq = ++settings.checkSeq;
  const { status, data } = await api('POST', '/api/settings/check', request()).catch(() => ({ status: 0, data: null }));
  if (seq !== settings.checkSeq) return;
  if (status !== 200) {
    renderCheck({ errors: [(data && data.error) || 'Cannot check the settings'], warnings: [], steps: [] });
    return;
  }
  renderCheck(data);
}

function renderCheck(check) {
  settings.hasErrors = check.errors.length > 0;
  const errors = $('check-errors');
  const warnings = $('check-warnings');
  errors.replaceChildren(...check.errors.map((text) => el('li', { text })));
  warnings.replaceChildren(...check.warnings.map((text) => el('li', { text })));
  const status = $('check-status');
  if (settings.hasErrors) {
    status.textContent = `${check.errors.length} error${check.errors.length === 1 ? '' : 's'}: cannot save`;
  } else if (check.warnings.length) {
    status.textContent = `Can be saved (${check.warnings.length} warning${check.warnings.length === 1 ? '' : 's'})`;
  } else {
    status.textContent = '✓ Check passed: can be saved';
  }

  const timeline = $('timeline');
  timeline.replaceChildren();
  if (!settings.hasErrors) {
    const initial = check.initial
      ? `UL ${check.initial.uplink} / DL ${check.initial.downlink} (the rule at 100% remaining)`
      : 'the Session-AMBR of the subscription';
    timeline.append(el('li', {}, el('span', { class: 'when', text: '0 s: ' }), `the 20 Mbps download starts, limited to ${initial}`));
    for (const step of check.steps) {
      const when = step.seconds === null ? 'never: ' : `about ${fmtSeconds(step.seconds)} s: `;
      timeline.append(el('li', {},
        el('span', { class: 'when', text: when }),
        `${fmtInt(step.bytes)} bytes left (${step.percent}%) → UL ${step.uplink} / DL ${step.downlink}; demo.sh waits for qer-${step.label}: ${fmtInt(Math.trunc(step.ulBps / 1000))} / ${fmtInt(Math.trunc(step.dlBps / 1000))} kbps`));
    }
  }
  updateSaveButton();
}

function updateSaveButton() {
  $('save').disabled = !settings.loaded || settings.hasErrors || settings.running;
  $('running-banner').hidden = !settings.running;
}

async function loadSettings() {
  const { status, data } = await api('GET', '/api/settings').catch(() => ({ status: 0, data: null }));
  if (status !== 200) {
    $('settings-error').textContent = 'Cannot read the settings';
    $('settings-error').hidden = false;
    return;
  }
  $('cfg-path').textContent = data.path || '(--core-dir not set)';
  $('limit-mib').value = String(+(data.limitBytes / MiB).toFixed(6));
  renderLimit();
  settings.running = data.running;
  $('command').textContent = data.command;
  if (data.error) {
    $('settings-error').textContent = data.error;
    $('settings-error').hidden = false;
    settings.hasErrors = true;
    updateSaveButton();
    return;
  }
  settings.loaded = true;
  $('rules-source').textContent = data.source.label;
  settings.rules = data.rules.map((r) => ({ ...r }));
  renderRules();
  renderCheck(data.check);
}

$('save').addEventListener('click', async () => {
  $('save').disabled = true;
  const status = $('save-status');
  status.className = '';
  status.textContent = 'Saving…';
  const { status: code, data } = await api('POST', '/api/settings', request()).catch(() => ({ status: 0, data: null }));
  if (code === 200 && data.saved) {
    status.className = 'ok';
    status.textContent = `✓ Saved; the previous file is backed up as ${data.backup}`;
    $('command').textContent = data.command;
    $('command-card').hidden = false;
    renderCheck(data.check);
    return;
  }
  status.className = 'error';
  status.textContent = (data && data.error) || 'Save failed';
  if (data && data.check) renderCheck(data.check);
  updateSaveButton();
});

$('copy').addEventListener('click', async () => {
  const text = $('command').textContent;
  try {
    await navigator.clipboard.writeText(text);
    $('copy').textContent = 'Copied';
  } catch (_) {
    const range = document.createRange();
    range.selectNodeContents($('command'));
    getSelection().removeAllRanges();
    getSelection().addRange(range);
    $('copy').textContent = 'Press Ctrl+C';
  }
  setTimeout(() => { $('copy').textContent = 'Copy'; }, 1500);
});

// ---------- Live ----------

const live = { data: null, hoverIndex: null, followLatest: true };
const STATUS = {
  none: ['No demo is running', ''],
  running: ['Running', 'running'],
  done: ['Finished', 'done'],
  ended: ['Ended (may have failed)', 'ended'],
};

async function poll() {
  try {
    const { status, data } = await api('GET', '/api/live');
    if (status !== 200) throw new Error(String(status));
    $('connection').hidden = true;
    live.data = data;
    const running = data.status === 'running';
    if (running !== settings.running) {
      settings.running = running;
      updateSaveButton();
    }
    if (!$('page-live').hidden) renderLive();
  } catch (_) {
    $('connection').hidden = false;
  }
}

function renderLive() {
  const data = live.data;
  if (!data) return;
  const [label, cls] = STATUS[data.status] || STATUS.none;
  const badge = $('run-status');
  badge.textContent = label;
  badge.className = 'badge ' + cls;
  $('run-name').textContent = data.run || '';
  $('rules-live').textContent = data.rulesSource ? `Rules from ${data.rulesSource}` : '';
  const none = data.status === 'none';
  document.querySelector('.run-head').hidden = none;
  $('no-run').hidden = !none;
  $('live-body').hidden = none;
  $('live-errors').replaceChildren(...data.errors.map((text) => el('li', { text })));
  if (none) return;
  renderQuota(data);
  renderAMBR(data.ambr);
  renderChart(data);
}

function renderQuota(data) {
  const meter = $('quota-meter');
  const marks = $('quota-marks');
  marks.replaceChildren();
  for (const tick of meter.querySelectorAll('.meter-tick')) tick.remove();
  if (data.limit === null) {
    $('quota-remaining').textContent = '—';
    $('quota-limit').textContent = 'Waiting for the subscription limit from the database…';
    $('quota-fill').style.width = '0';
    $('quota-note').textContent = '';
    return;
  }
  const remaining = data.remaining === null ? data.limit : data.remaining;
  const share = data.limit > 0 ? Math.max(0, Math.min(1, remaining / data.limit)) : 0;
  $('quota-remaining').textContent = `${fmtInt(remaining)} bytes`;
  $('quota-limit').textContent = `${fmtMiB(remaining)} left (${(share * 100).toFixed(1)}%) of ${fmtInt(data.limit)} bytes (${fmtMiB(data.limit)})`;
  $('quota-fill').style.width = (share * 100) + '%';
  meter.setAttribute('aria-valuemax', String(data.limit));
  meter.setAttribute('aria-valuenow', String(remaining));
  meter.setAttribute('aria-valuetext', `${fmtInt(remaining)} bytes left`);

  for (const threshold of data.thresholds) {
    if (threshold.percent >= 100) continue;
    const position = data.limit > 0 ? (threshold.bytes / data.limit) * 100 : 0;
    const tick = el('div', { class: 'meter-tick' });
    tick.style.left = position + '%';
    meter.append(tick);
    const rate = threshold.downlink ? `DL ${threshold.downlink}` : 'monitoring stops';
    const mark = el('div', { class: 'meter-mark' + (position < 8 ? ' start' : position > 92 ? ' end' : '') },
      el('b', { text: `${threshold.percent}%` }), ` ${fmtInt(threshold.bytes)} B`, el('br'), rate);
    mark.style.left = position + '%';
    marks.append(mark);
  }

  const notes = [];
  notes.push(data.remainingSource === 'log'
    ? 'From the PCF log (the database can no longer be read).'
    : 'From the database of this run. The PCF updates the remaining quota only when a usage report arrives.');
  if (data.urrThreshold !== null) {
    notes.push(data.urrThreshold > 0
      ? `Usage report threshold (URR) the SMF gave the UPF: report after ${fmtInt(data.urrThreshold)} more bytes.`
      : 'The quota is used up and usage monitoring has stopped.');
  }
  $('quota-note').textContent = notes.join(' ');
}

const AMBR_STATE = {
  ok: ['✅', 'Match'],
  updating: ['⏳', 'Updating'],
  mismatch: ['❌', 'Mismatch'],
  waiting: ['…', 'Waiting for data'],
};

function renderAMBR(table) {
  for (const direction of ['ul', 'dl']) {
    const row = document.querySelector(`#ambr tr[data-dir="${direction}"]`);
    for (const column of table.columns) {
      const cell = row.querySelector(`td[data-col="${column.key}"]`);
      cell.className = '';
      if (column.source === 'default') {
        cell.textContent = 'Subscription default';
        cell.className = 'muted';
      } else if (column.source === 'none') {
        cell.textContent = '—';
        cell.className = 'muted';
      } else if (!column.value) {
        cell.textContent = '…';
        cell.className = 'muted';
      } else {
        cell.textContent = fmtInt(column.value[direction]);
        cell.title = fmtKbps(column.value[direction]);
      }
    }
    const [icon, text] = AMBR_STATE[table.rows[direction]] || AMBR_STATE.waiting;
    const state = row.querySelector('td[data-col="state"]');
    state.replaceChildren(el('span', { class: 'state ' + table.rows[direction] }, el('span', { 'aria-hidden': 'true', text: icon }), text));
  }
}

// The throughput chart: one series, Mbps against seconds since the first sample, with a vertical
// line at each Session-AMBR QER update of the SMF.
function renderChart(data) {
  const box = $('chart');
  const points = data.throughput;
  box.replaceChildren();
  const width = Math.max(320, box.clientWidth || 640);
  let height = 276;
  const m = { left: 44, right: 16, top: 46, bottom: 30 };
  const plotW = width - m.left - m.right;
  const plotH = height - m.top - m.bottom;
  const root = svg('svg', { viewBox: `0 0 ${width} ${height}`, role: 'img', 'aria-label': 'UE downlink throughput (Mbps) over time (seconds)' });
  box.append(root);

  if (points.length === 0) {
    root.append(svg('text', { x: width / 2, y: height / 2, 'text-anchor': 'middle', class: 'empty-chart' },
      data.status === 'running' ? 'Waiting for traffic on the UE\'s ueTun0…' : 'No throughput data for this run (it is collected only while a demo runs)'));
    renderChartTable(data, null);
    return;
  }

  // 0 s is the run's first sample; a run longer than an hour shows its last hour.
  const t0 = data.throughputStart || points[0].t;
  const seconds = (t) => (t - t0) / 1000;
  const firstS = seconds(points[0].t);
  const lastS = seconds(points[points.length - 1].t);
  const maxTicks = Math.max(2, Math.floor(plotW / 90));
  const xStep = [10, 30, 60, 120, 300, 600, 900].find((step) => (lastS - firstS) / step <= maxTicks) ?? 1800;
  const xMin = Math.floor(firstS / xStep) * xStep;
  const xMax = Math.max(xMin + 60, Math.ceil(lastS / xStep) * xStep);
  const x = (s) => m.left + ((s - xMin) / (xMax - xMin)) * plotW;

  // Each QER update: a vertical line up to its label. A label takes the lowest row where it does
  // not run into another; the chart grows upwards for the rows beyond two.
  const events = svg('g', { class: 'event' });
  root.append(events);
  const rowRight = [];
  const labels = [];
  for (const update of data.qerUpdates) {
    const s = seconds(update.t);
    if (s < xMin || s > xMax) continue;
    const px = x(s);
    const label = svg('text', { x: px + 4, y: 0 }, `QER → ${fmtKbps(update.dl)}`);
    events.append(label);
    const w = label.getBBox().width;
    const end = px + 4 + w > width - 4;
    const left = end ? px - 4 - w : px + 4;
    let row = rowRight.findIndex((right) => left > right + 6);
    if (row < 0) row = rowRight.length;
    rowRight[row] = left + w;
    labels.push({ label, px, end, row });
  }
  m.top += Math.max(0, rowRight.length - 2) * 17;
  height = m.top + plotH + m.bottom;
  root.setAttribute('viewBox', `0 0 ${width} ${height}`);

  const peak = Math.max(...points.map((p) => p.mbps));
  const yStep = peak > 50 ? 10 : 5;
  const yMax = Math.max(25, Math.ceil((peak * 1.1) / yStep) * yStep);
  const y = (v) => m.top + plotH - (v / yMax) * plotH;

  const grid = svg('g', { class: 'grid' });
  for (let v = 0; v <= yMax; v += yStep) {
    if (v > 0) grid.append(svg('line', { x1: m.left, x2: m.left + plotW, y1: y(v), y2: y(v) }));
    root.append(svg('text', { x: m.left - 8, y: y(v) + 4, 'text-anchor': 'end' }, String(v)));
  }
  for (let s = xMin; s <= xMax; s += xStep) {
    root.append(svg('text', { x: x(s), y: m.top + plotH + 18, 'text-anchor': 'middle' }, xStep >= 60 ? `${s / 60} min` : `${s} s`));
  }
  root.append(grid);
  root.append(svg('line', { class: 'axis-line', x1: m.left, x2: m.left + plotW, y1: y(0), y2: y(0) }));

  root.append(events); // above the grid
  for (const { label, px, end, row } of labels) {
    const labelY = m.top - 12 - row * 17;
    label.setAttribute('x', end ? px - 4 : px + 4);
    label.setAttribute('y', labelY);
    label.setAttribute('text-anchor', end ? 'end' : 'start');
    events.prepend(svg('line', { x1: px, x2: px, y1: labelY - 10, y2: m.top + plotH })); // under the labels
  }

  const line = points.map((p, i) => `${i ? 'L' : 'M'}${x(seconds(p.t)).toFixed(1)},${y(p.mbps).toFixed(1)}`).join('');
  const lastX = x(lastS).toFixed(1);
  root.append(svg('path', { class: 'wash', d: `${line}L${lastX},${y(0)}L${x(firstS).toFixed(1)},${y(0)}Z` }));
  root.append(svg('path', { class: 'series', d: line }));
  const last = points[points.length - 1];
  root.append(svg('circle', { class: 'end-dot', cx: lastX, cy: y(last.mbps), r: 4 }));
  root.append(svg('text', { x: Math.min(x(lastS) + 8, width - 4), y: y(last.mbps) - 8, 'text-anchor': x(lastS) > width - 60 ? 'end' : 'start', class: 'end-label' }, `${last.mbps.toFixed(1)}`));

  // Hover and keyboard: a crosshair snapped to the nearest sample, and a tooltip.
  const crosshair = svg('line', { class: 'crosshair', y1: m.top, y2: m.top + plotH, visibility: 'hidden' });
  const focusDot = svg('circle', { class: 'end-dot', r: 4, visibility: 'hidden' });
  root.append(crosshair, focusDot);
  const tooltip = el('div', { class: 'tooltip', hidden: '' });
  box.append(tooltip);
  const show = (index) => {
    live.hoverIndex = index;
    if (index === null) {
      crosshair.setAttribute('visibility', 'hidden');
      focusDot.setAttribute('visibility', 'hidden');
      tooltip.hidden = true;
      return;
    }
    const p = points[index];
    const px = x(seconds(p.t));
    crosshair.setAttribute('x1', px);
    crosshair.setAttribute('x2', px);
    crosshair.setAttribute('visibility', 'visible');
    focusDot.setAttribute('cx', px);
    focusDot.setAttribute('cy', y(p.mbps));
    focusDot.setAttribute('visibility', 'visible');
    tooltip.replaceChildren(
      el('div', {}, el('span', { class: 'key' }), el('span', { class: 'value', text: `${p.mbps.toFixed(2)} Mbps` })),
      el('div', { class: 'label', text: `${seconds(p.t).toFixed(0)} s · UE downlink` }));
    tooltip.hidden = false;
    const scale = box.clientWidth / width;
    const left = px * scale;
    tooltip.style.left = (left > box.clientWidth - 160 ? left - 150 : left + 12) + 'px';
    tooltip.style.top = Math.max(0, y(p.mbps) * scale - 50) + 'px';
  };
  const nearest = (clientX) => {
    const rect = root.getBoundingClientRect();
    const s = xMin + ((clientX - rect.left) * (width / rect.width) - m.left) / plotW * (xMax - xMin);
    let best = 0;
    points.forEach((p, i) => { if (Math.abs(seconds(p.t) - s) < Math.abs(seconds(points[best].t) - s)) best = i; });
    return best;
  };
  root.addEventListener('pointermove', (event) => show(nearest(event.clientX)));
  root.addEventListener('pointerleave', () => show(null));
  root.setAttribute('tabindex', '0');
  root.addEventListener('focus', () => show(live.hoverIndex ?? points.length - 1));
  root.addEventListener('blur', () => show(null));
  root.addEventListener('keydown', (event) => {
    const current = live.hoverIndex ?? points.length - 1;
    if (event.key === 'ArrowLeft') show(Math.max(0, current - 1));
    else if (event.key === 'ArrowRight') show(Math.min(points.length - 1, current + 1));
    else return;
    event.preventDefault();
  });
  if (live.hoverIndex !== null && live.hoverIndex < points.length) show(live.hoverIndex);
  renderChartTable(data, t0);
}

function renderChartTable(data, t0) {
  const details = document.querySelector('.table-view');
  const body = $('chart-table').tBodies[0];
  if (!details.open && body.childElementCount) return;
  const rows = data.throughput.map((p) => ({ t: p.t, mbps: p.mbps.toFixed(2), event: '' }));
  for (const update of data.qerUpdates) rows.push({ t: update.t, mbps: '', event: `SMF updated the QER: ${update.text}` });
  rows.sort((a, b) => a.t - b.t);
  const base = t0 ?? (rows.length ? rows[0].t : 0);
  body.replaceChildren(...rows.map((r) => el('tr', {},
    el('td', { text: ((r.t - base) / 1000).toFixed(1) }), el('td', { text: r.mbps }), el('td', { text: r.event }))));
}
document.querySelector('.table-view').addEventListener('toggle', () => {
  if (live.data) renderChartTable(live.data, live.data.throughput.length ? live.data.throughputStart || live.data.throughput[0].t : null);
});
window.addEventListener('resize', () => { if (!$('page-live').hidden) renderLive(); });

// ---------- Start ----------

loadSettings();
poll();
setInterval(poll, 1000);
if (location.hash === '#live') selectTab($('tab-live'));
window.addEventListener('hashchange', () => {
  const tab = location.hash === '#live' ? $('tab-live') : $('tab-settings');
  if (tab.getAttribute('aria-selected') !== 'true') selectTab(tab);
});
