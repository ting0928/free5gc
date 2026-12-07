"""Replay one single-session trial. Inputs are never combined across directories."""
import argparse
import csv
import json
import statistics
import subprocess
import xml.etree.ElementTree as ET
from pathlib import Path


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


def analyze(root, case, out):
    data = json.loads((root / f'{case}.json').read_text())
    if data.get('error') or data['end']['sum_received']['bytes'] <= 0:
        raise ValueError('incomplete iperf run')
    samples = [i['sum'] for i in data['intervals'] if not i['sum']['omitted'] and not i['sum']['sender']]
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
            before = 52_428_800  # No stored balance. The fixed subscription grants 50 MiB.
        if before - after != used:
            raise ValueError('UDR settlement differs from the monitoring URR')
        print(f'URR minus application: {used-received:+d} bytes ({(used-received)/received*100:+.5f}%); UDR debit: {before-after} bytes.')
        return
    thresholds = [t for t, _, reached in reports if reached]
    if len(thresholds) != 2 or len(updates) != 2 or after != 0:
        raise ValueError('expected two threshold reports and two QER updates ending at zero quota')
    epoch = data['start']['timestamp']['timesecs']
    with (out / 'latency.csv').open('w', newline='') as f:
        w = csv.writer(f); w.writerow(('target_Mbps', 'report_to_update_ms', 'report_to_accepted_response_ms', 'first_low_interval_end_upper_bound_s'))
        for n, (report, (request, seq, target)) in enumerate(zip(thresholds, updates)):
            ack = acks[seq]
            if not report <= request <= ack or n == 0 and ack >= thresholds[1]:
                raise ValueError('PFCP report, update and acknowledgement do not match')
            # iperf3 stores its start epoch in whole seconds; do not claim sub-second packet accuracy.
            interval = next(x for x in samples if epoch + x['start'] >= report and x['bits_per_second'] <= target * 1.15)
            upper = epoch + 1 + interval['end'] - report
            w.writerow((target/1e6, round((request-report)*1000, 3), round((ack-report)*1000, 3), round(upper, 3)))
            print(f'{target/1e6:g} Mbps: PFCP acknowledgement {(ack-report)*1000:.3f} ms; first qualifying receiver interval ends within {upper:.3f} s of report.')
    points = ' '.join(f"{68+700*x['end']/samples[-1]['end']:.2f},{245-9*x['bits_per_second']/1e6:.2f}" for x in samples)
    ticks = ''.join(f'<text x="54" y="{249-9*v}" text-anchor="end">{v}</text><path d="M60 {245-9*v}h710" stroke="#ccc"/>' for v in (0,5,10,15,20,25))
    (out/'throughput.svg').write_text(f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 810 290" role="img"><title>UDP receiver throughput in one PDU session</title><rect width="810" height="290" fill="white"/><g font-family="sans-serif" font-size="14" fill="#172534">{ticks}<text x="12" y="14">Mbps</text><text x="60" y="274">0 s</text><text x="727" y="274">{samples[-1]["end"]:.0f} s</text><polyline fill="none" stroke="#175da4" stroke-width="3" points="{points}"/></g></svg>\n')
    for lo, hi in ((2,8),(15,25),(38,47)):
        print(f'{lo} to {hi} s median receiver: {statistics.median(x["bits_per_second"] for x in samples if lo <= x["start"] < hi)/1e6:.3f} Mbps.')


if __name__ == '__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('run', type=Path); p.add_argument('--case', choices=('regression','partial'), required=True); p.add_argument('--out-dir', type=Path, required=True)
    args = p.parse_args(); analyze(args.run, args.case, args.out_dir)
