import argparse
from collections import Counter
import json
from pathlib import Path
import subprocess
import sys
import xml.etree.ElementTree as ET

from analyze import field


def dissect(root, name, *args):
    with (root / name).open('rb') as stream:
        return subprocess.check_output(['tshark', '-n', '-r', '-', *args], stdin=stream)


def pfcp(root):
    monitors, reports, updates, accepted = {}, {}, set(), set()
    capture = dissect(root, 'control.pcap', '-Y', 'pfcp', '-T', 'pdml')
    for packet in ET.fromstring(capture).iter('packet'):
        ip, proto = packet.find("proto[@name='ip']"), packet.find("proto[@name='pfcp']")
        src, dst = field(ip, 'ip.src'), field(ip, 'ip.dst')
        frame = int(field(packet, 'frame.number'))
        seq = field(proto, 'pfcp.seqno')
        if field(proto, 'pfcp.msg_type') == '53' and field(proto, 'pfcp.cause') == '1':
            accepted.add((src, seq))
        for group in proto.findall('field'):
            kind = field(group, 'pfcp.ie_type')
            urr = field(group, 'pfcp.urr_id')
            threshold = field(group, 'pfcp.volume_threshold.tovol')
            if kind == '6' and threshold is not None and field(group, 'pfcp.measurement_info.mnop') == 'True':
                monitors.setdefault((dst, urr), (frame, int(threshold)))
            if kind == '14' and field(group, 'pfcp.ul_mbr') == '10000':
                updates.add((dst, seq))
            if kind not in ('78', '79', '80') or (src, urr) not in monitors:
                continue
            if (sequence := field(group, 'pfcp.ur_seqn')) is None:
                raise ValueError(f'monitoring report in frame {frame} has no UR-SEQN')
            reports.setdefault((src, urr, sequence), (
                frame,
                int(field(group, 'pfcp.volume_measurement.tovol')),
                field(group, 'pfcp.usage_report_trigger_flags.volth') == 'True',
                field(group, 'pfcp.usage_report_trigger.term') == 'True',
            ))
    return monitors, reports, updates & accepted


def verify(root, primary, edge):
    limit = 50 * 1024 * 1024
    trials = [json.loads((root / f'{label}.json').read_text()) for label in ('primary', 'edge')]
    endpoints = [{(peer['local_host'], peer['remote_host']) for peer in result['start']['connected']} for result in trials]
    if any(result.get('error') for result in trials) or len(endpoints[0]) != 1 or endpoints[0] != endpoints[1]:
        raise ValueError('iperf trials did not use the same UE and destination')
    delivered = [result['end']['sum_received']['bytes'] for result in trials]
    if not all(0 < amount < limit // 2 for amount in delivered) or sum(delivered) <= limit // 2:
        raise ValueError('traffic must cross the first quota threshold in aggregate only')
    destinations = Counter(dissect(root, 'gtp.pcap', '-Y', 'gtp', '-T', 'fields', '-E', 'occurrence=f', '-e', 'ip.dst').decode().splitlines())
    if not all(destinations[anchor] for anchor in (primary, edge)):
        raise ValueError('missing GTP-U traffic to either anchor')
    print(f'GTP-U to primary {primary}: {destinations[primary]} packets, {delivered[0]} receiver bytes')
    print(f'GTP-U to edge {edge}: {destinations[edge]} packets, {delivered[1]} receiver bytes')

    monitors, reports, accepted = pfcp(root)
    if not monitors:
        raise ValueError('capture has no monitoring URR')
    for (anchor, urr), (frame, threshold) in sorted(monitors.items()):
        print(f'Frame {frame}: {anchor} URR {urr}, initial threshold {threshold} bytes')
    for (anchor, urr, _), (frame, volume, crossed, final) in sorted(reports.items(), key=lambda item: item[1][0]):
        trigger = 'TERMR' if final else 'VOLTH' if crossed else 'OTHER'
        print(f'Frame {frame}: {anchor} URR {urr}, {trigger} {volume} bytes')
    before, after = [int((root / f'{label}-release.txt').read_text()) for label in ('before', 'after')]
    metered = sum(volume for _, volume, _, _ in reports.values())
    print(f'UDR before release {before}, after release {after}, sum of monitoring reports {metered} bytes')
    errors = []
    if not any(crossed for _, _, crossed, _ in reports.values()) or not accepted:
        errors.append('aggregate quota crossing did not produce both monitoring VOLTH and accepted 10 Mbps Update QER')
    if not 0 <= after <= before <= limit or limit - after != min(limit, metered) or not sum(delivered) <= metered <= sum(delivered) * 1.10:
        errors.append('monitoring URRs and UDR did not account for the delivered traffic once')
    for error in errors:
        print(error, file=sys.stderr)
    print('ULCL_ACCOUNTING_FAIL' if errors else 'ULCL_ACCOUNTING_PASS')
    return bool(errors)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description='Validate one ULCL traffic influence trial')
    parser.add_argument('run', type=Path)
    parser.add_argument('--primary', default='10.0.3.2')
    parser.add_argument('--edge', default='10.0.4.2')
    args = parser.parse_args()
    sys.exit(verify(args.run, args.primary, args.edge))
