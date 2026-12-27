"""Replay one single-session trial. Inputs are never combined across directories."""
import argparse
import csv
import json
import math
import os
import re
import statistics
import subprocess
import xml.etree.ElementTree as ET
from pathlib import Path

# The archived runs (evidence/live, evidence/final, evidence/validation/live) keep no PCF
# configuration: they are checked with the steps and the receiver windows they were recorded with.
LEGACY_STEPS = [('mid', 10_000, 10_000), ('low', 1_000, 1_000)]
LEGACY_WINDOWS = [(2, 8), (15, 25), (38, 47)]
LEGACY_LIMIT = 52_428_800  # 50 MiB, the default LIMIT_BYTES of demo.sh
CONSOLE = Path(__file__).resolve().parent / 'console' / 'umc-console'
# Receiver windows, in seconds of the iperf3 run: the first starts LEAD s after the start, the others
# SETTLE s after a Session-AMBR change; a window needs MIN_SAMPLES intervals to give a median.
LEAD, SETTLE, MIN_SAMPLES = 2, 3, 3


def add_profile_args(parser):
    group = parser.add_argument_group(
        'expected steps',
        'The QER steps a run should show come from the PCF configuration it used, through '
        '"umc-console expect". Without --pcfcfg, it is RUN/private/config/pcfcfg.yaml, the copy demo.sh '
        'makes; a run without one, as the archived evidence, is checked with the fixed steps it was '
        'recorded with.')
    group.add_argument('--pcfcfg', type=Path, help='PCF configuration file the run used')
    group.add_argument('--dnn', default='internet', help='DNN of the session (default: %(default)s)')
    group.add_argument('--sst', default='1', help="SST of the session's S-NSSAI (default: %(default)s)")
    group.add_argument('--sd', default='010203', help="SD of the session's S-NSSAI (default: %(default)s)")
    group.add_argument('--console', type=Path, default=Path(os.environ.get('UMC_CONSOLE', CONSOLE)),
                       help='umc-console executable (default: $UMC_CONSOLE, else console/umc-console)')


def expected_steps(root, args):
    """Return the QER steps of the run, as (label, ul_kbps, dl_kbps), and the PCF configuration they
    come from: None for an archived run."""
    pcfcfg = args.pcfcfg or root / 'private' / 'config' / 'pcfcfg.yaml'
    recorded = sorted(p.name for p in root.glob('qer-*.json') if p.name != 'qer-before.json')
    if args.pcfcfg is None and not pcfcfg.exists():
        if recorded == ['qer-low.json', 'qer-mid.json']:
            return LEGACY_STEPS, None
        raise ValueError(f'{root} has no private/config/pcfcfg.yaml: give --pcfcfg, the PCF configuration of the run')
    if not os.access(args.console, os.X_OK):
        raise ValueError(f'{args.console} is not executable: build it with "make -C console", or set UMC_CONSOLE')
    result = subprocess.run([args.console, 'expect', '--pcfcfg', pcfcfg, '--dnn', args.dnn, '--sst', args.sst,
                             '--sd', args.sd], capture_output=True, text=True)
    if result.returncode:
        raise ValueError(f'umc-console expect rejects {pcfcfg}: {result.stderr.strip().splitlines()[-1]}')
    steps = [(label, int(ul), int(dl)) for label, ul, dl in (line.split() for line in result.stdout.splitlines())]
    expected = sorted(f'qer-{label}.json' for label, _, _ in steps)
    if recorded != expected:
        raise ValueError(f'{pcfcfg} gives {", ".join(expected)}, but the run recorded {", ".join(recorded) or "none"}: '
                         'it is not the configuration of this run')
    return steps, pcfcfg


def rate_text(ul_kbps, dl_kbps):
    def text(kbps):
        return f'{kbps // 1000} Mbps' if kbps % 1000 == 0 else f'{kbps} kbps'
    return f'{text(ul_kbps)} UL/DL' if ul_kbps == dl_kbps else f'UL {text(ul_kbps)} / DL {text(dl_kbps)}'


def iperf_finished(data):
    """Whether iperf3 ran as demo.sh ends it: for its whole duration, or until the stop file."""
    received, error = data['end']['sum_received'], data.get('error')
    if received['bytes'] <= 0:
        return False
    if error:
        return error.startswith('interrupt - ')  # demo.sh interrupts iperf3 once the stop file appears
    duration = data['start']['test_start']['duration']
    return duration > 0 and received['seconds'] >= duration - 1


def receiver_samples(data):
    return [i['sum'] for i in data['intervals'] if not i['sum']['omitted'] and not i['sum']['sender']]


def change_windows(data, changes):
    """Return a receiver window [lo, hi) of interval starts for each Session-AMBR in force: from the
    start of iperf3, then from each change, given in epoch seconds. iperf3 stores its start epoch in
    whole seconds, so a change at m s of the run happened within (m - 1, m]: a window ends with the
    1 s interval that ends 1 s before the next change."""
    start = data['start']['timestamp']['timesecs']
    marks = [t - start for t in changes]
    return list(zip([LEAD] + [m + SETTLE for m in marks], [m - 2 for m in marks] + [math.inf]))


def receiver_medians(samples, windows):
    """Median receiver Mbps of the intervals that start in each window, leaving out the short last
    interval of a run; None for a window with fewer than MIN_SAMPLES intervals."""
    medians = []
    for lo, hi in windows:
        rates = [x['bits_per_second'] for x in samples if lo <= x['start'] < hi and x['seconds'] > 0.5]
        medians.append(statistics.median(rates) / 1e6 if len(rates) >= MIN_SAMPLES else None)
    return medians


def window_text(lo, hi):
    def text(seconds):
        return f'{seconds:.1f}'.removesuffix('.0')
    return f'{text(lo)} s to the end' if math.isinf(hi) else f'{text(lo)} to {text(hi)} s'


def session_start_remaining(root):
    """The remaining usage the PCF read from the UDR at session start, from the run's policy.log."""
    found = re.search(r'volume threshold \d+ bytes \((\d+) of \d+ bytes remaining\)', (root / 'policy.log').read_text())
    if not found:
        raise ValueError(f'{root / "policy.log"} has no usage monitoring start')
    return int(found.group(1))


def field(node, name):
    child = node.find(f".//field[@name='{name}']")
    return child.get('show') if child is not None else None


def pfcp(path):
    with path.open('rb') as src:
        xml = subprocess.check_output(['tshark', '-n', '-r', '-', '-Y', 'pfcp && pfcp.msg_type != 1 && pfcp.msg_type != 2', '-T', 'pdml'], stdin=src)
    reports, updates, accepted, seen = [], [], {}, set()
    monitor = ambr = session = None
    for pkt in ET.fromstring(xml).iter('packet'):
        proto = pkt.find("proto[@name='pfcp']")
        msg, seq = field(proto, 'pfcp.msg_type'), field(proto, 'pfcp.seqno')
        timestamp = float(field(pkt, 'frame.time_epoch'))
        for group in proto.findall('field'):
            ie = group.find("field[@name='pfcp.ie_type']")
            if ie is None:
                continue
            kind = int(ie.get('show'))
            uid, qid = field(group, 'pfcp.urr_id'), field(group, 'pfcp.qer_id')
            if kind == 6 and field(group, 'pfcp.volume_threshold.tovol') and field(group, 'pfcp.measurement_info.mnop') == 'True':
                if monitor is not None:
                    raise ValueError('capture must contain one session and one monitoring URR')
                monitor = uid
            if kind == 7 and field(group, 'pfcp.ul_mbr') and not field(group, 'pfcp.qfi_value'):
                ambr = qid
            if kind in (78, 79, 80) and monitor and uid == monitor:
                key = (uid, field(group, 'pfcp.ur_seqn'))
                if key not in seen:
                    reports.append((timestamp, int(field(group, 'pfcp.volume_measurement.tovol')), field(group, 'pfcp.usage_report_trigger_flags.volth') == 'True'))
                    seen.add(key)
            if kind == 14 and ambr and qid == ambr:
                updates.append((timestamp, seq, int(field(group, 'pfcp.dl_mbr')) * 1000))
        if msg == '51':
            if session is not None:
                raise ValueError('multiple PFCP sessions in capture')
            session = field(proto, 'pfcp.seid')
        if msg == '53' and field(proto, 'pfcp.cause') == '1':
            accepted[seq] = timestamp
    if not monitor or not ambr or not session or not reports:
        raise ValueError('missing monitored session, QER or usage reports')
    return reports, updates, accepted


def analyze(root, case, out, steps=LEGACY_STEPS, config=None, limit=LEGACY_LIMIT):
    """config is the PCF configuration steps come from, None for an archived run; limit is the usage
    limit of a partial run without a stored balance."""
    data = json.loads((root / f'{case}.json').read_text())
    if case == 'partial' and (data.get('error') or data['end']['sum_received']['bytes'] <= 0):
        raise ValueError('incomplete iperf run')
    if case == 'regression' and not iperf_finished(data):
        raise ValueError('incomplete iperf run')
    samples = receiver_samples(data)
    if not samples:
        raise ValueError('expected reverse-mode receiver intervals')
    out.mkdir(exist_ok=True, parents=True)
    with (out / 'receiver.csv').open('w', newline='') as f:
        w = csv.writer(f); w.writerow(('start_s', 'end_s', 'application_bytes', 'receiver_Mbps'))
        for x in samples:
            w.writerow((x['start'], x['end'], x['bytes'], x['bits_per_second'] / 1e6))
    reports, updates, acks = pfcp(root / f'{case}.pcap')
    received = data['end']['sum_received']['bytes']
    used = sum(size for _, size, _ in reports)
    after = int((root / f'{case}.after').read_text())
    print(f'Receiver application bytes: {received}; monitored URR bytes: {used}; UDR remaining bytes: {after}.')
    if case == 'partial':
        before = int((root / 'partial.before').read_text())
        if before == -1:
            before = limit  # No stored balance: the subscription grants its whole limit.
        if before - after != used:
            raise ValueError('UDR settlement differs from the monitoring URR')
        print(f'URR minus application: {used-received:+d} bytes ({(used-received)/received*100:+.5f}%); UDR debit: {before-after} bytes.')
        return
    if config is not None:
        print(f'Expected QER steps from {config}: ' + ', '.join(f'{label} {rate_text(ul, dl)}' for label, ul, dl in steps))
    got, want = [target // 1000 for _, _, target in updates], [dl for _, _, dl in steps]
    if got != want:
        raise ValueError(f'expected QER updates to DL {want} kbps, got {got}')
    before = session_start_remaining(root)
    if after != max(0, before - used):
        raise ValueError(f'UDR remaining {after} bytes, but {before} at session start less {used} monitored bytes leaves {max(0, before - used)}')
    thresholds = [t for t, _, reached in reports if reached]
    epoch = data['start']['timestamp']['timesecs']
    paired = set()
    with (out / 'latency.csv').open('w', newline='') as f:
        w = csv.writer(f); w.writerow(('target_Mbps', 'report_to_update_ms', 'report_to_accepted_response_ms', 'first_low_interval_end_upper_bound_s'))
        for request, seq, target in updates:
            # Each update answers the last threshold report before it, and is accepted before the next.
            report = max((t for t in thresholds if t <= request), default=None)
            later = [t for t in thresholds if t > request]
            ack = acks.get(seq)
            if report is None or report in paired or ack is None or ack < request or later and ack >= later[0]:
                raise ValueError('PFCP report, update and acknowledgement do not match')
            paired.add(report)
            # iperf3 stores its start epoch in whole seconds; do not claim sub-second packet accuracy.
            interval = next((x for x in samples if epoch + x['start'] >= report and x['bits_per_second'] <= target * 1.15), None)
            if interval is None:
                w.writerow((target/1e6, round((request-report)*1000, 3), round((ack-report)*1000, 3), ''))
                print(f'{target/1e6:g} Mbps: PFCP acknowledgement {(ack-report)*1000:.3f} ms; no receiver interval at that rate before the end.')
                continue
            upper = epoch + 1 + interval['end'] - report
            w.writerow((target/1e6, round((request-report)*1000, 3), round((ack-report)*1000, 3), round(upper, 3)))
            print(f'{target/1e6:g} Mbps: PFCP acknowledgement {(ack-report)*1000:.3f} ms; first qualifying receiver interval ends within {upper:.3f} s of report.')
    points = ' '.join(f"{68+700*x['end']/samples[-1]['end']:.2f},{245-9*x['bits_per_second']/1e6:.2f}" for x in samples)
    ticks = ''.join(f'<text x="54" y="{249-9*v}" text-anchor="end">{v}</text><path d="M60 {245-9*v}h710" stroke="#ccc"/>' for v in (0,5,10,15,20,25))
    (out/'throughput.svg').write_text(f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 810 290" role="img"><title>UDP receiver throughput in one PDU session</title><rect width="810" height="290" fill="white"/><g font-family="sans-serif" font-size="14" fill="#172534">{ticks}<text x="12" y="14">Mbps</text><text x="60" y="274">0 s</text><text x="727" y="274">{samples[-1]["end"]:.0f} s</text><polyline fill="none" stroke="#175da4" stroke-width="3" points="{points}"/></g></svg>\n')
    windows = LEGACY_WINDOWS if config is None else change_windows(data, [request for request, _, _ in updates])
    for (lo, hi), median in zip(windows, receiver_medians(samples, windows)):
        if median is None:
            print(f'{window_text(lo, hi)}: fewer than {MIN_SAMPLES} receiver intervals, not measured.')
        else:
            print(f'{window_text(lo, hi)} median receiver: {median:.3f} Mbps.')


if __name__ == '__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('run', type=Path); p.add_argument('--case', choices=('regression','partial'), required=True); p.add_argument('--out-dir', type=Path, required=True)
    p.add_argument('--limit', type=int, default=LEGACY_LIMIT, help='partial: the usage limit when partial.before is -1, no stored balance (default: %(default)s)')
    add_profile_args(p)
    args = p.parse_args()
    steps, config = expected_steps(args.run, args) if args.case == 'regression' else (None, None)
    analyze(args.run, args.case, args.out_dir, steps, config, args.limit)
