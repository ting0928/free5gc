import csv
import json
import statistics
import subprocess
import sys
from pathlib import Path


def require(condition, message):
    if not condition:
        raise ValueError(message)


def packets(pcap, display_filter, fields):
    cmd = ['tshark', '-o', 'nas-5gs.null_decipher:TRUE', '-n', '-r', '-', '-Y', display_filter, '-T', 'fields']
    for field in fields:
        cmd.extend(('-e', field))
    with pcap.open('rb') as stream:
        rows = subprocess.check_output(cmd, stdin=stream, text=True).splitlines()
    return list(csv.reader(rows, delimiter='\t'))


def nas_bps(unit, value):
    rank = int(unit, 0) - 1
    require(0 <= rank < 25, f'unsupported NAS bitrate unit {unit}')
    group, shift = divmod(rank, 5)
    return int(value, 0) * 1000 ** (group + 1) * 4 ** shift


def verify(root):
    pcap = root / 'regression.pcap'
    ids = ['ngap.AMF_UE_NGAP_ID', 'ngap.RAN_UE_NGAP_ID']
    nas = ['nas-5gs.proc_trans_id', 'nas-5gs.pdu_session_id']
    req = packets(pcap, 'ngap.PDUSessionResourceModifyRequest_element && nas-5gs.sm.message_type == 0xcb',
                  ['frame.number', *ids, 'ngap.pDUSessionID', *nas,
                   'ngap.pDUSessionAggregateMaximumBitRateUL', 'ngap.pDUSessionAggregateMaximumBitRateDL',
                   'nas-5gs.sm.unit_for_session_ambr_ul', 'nas-5gs.sm.session_ambr_ul',
                   'nas-5gs.sm.unit_for_session_ambr_dl', 'nas-5gs.sm.session_ambr_dl'])
    responses = packets(pcap, 'ngap.PDUSessionResourceModifyResponse_element && ngap.PDUSessionResourceModifyResponseTransfer_element',
                        ['frame.number', *ids, 'ngap.pDUSessionID'])
    completes = packets(pcap, 'nas-5gs.sm.message_type == 0xcc', ['frame.number', *ids, *nas])
    require(len(req) == len(responses) == len(completes) == 2,
            f'expected two changes, got {len(req)} commands, {len(responses)} NGAP successes, {len(completes)} NAS completes')
    require(req[0][1:4] == req[1][1:4], 'UE or session changed between steps')
    initial = json.loads((root / 'qer-before.json').read_text())
    first, = [q for q in initial if q['QFI'] == 0 and q['PDRIDs']]
    qer_identity = (first['SEID'], first['ID'])
    for i, (label, bps) in enumerate((('mid', 10_000_000), ('low', 1_000_000))):
        frame, amf, ran, session, pti, nas_session, ng_ul, ng_dl, u_unit, ul, d_unit, dl = req[i]
        require(amf and ran and session and pti == '0' and set(nas_session.split(',')) == {session}, f'wrong IDs in frame {frame}: {req[i]}')
        require(int(ng_ul) == int(ng_dl) == nas_bps(u_unit, ul) == nas_bps(d_unit, dl) == bps, f'wrong AMBR in frame {frame}: {req[i]}')
        rf, *target = responses[i]; cf, ca, cr, cp, cs = completes[i]
        stop = int(req[i + 1][0]) if i == 0 else float('inf')
        require(target == [amf, ran, session] and [ca, cr, cp] == [amf, ran, pti] and set(cs.split(',')) == {session}, 'response identifiers differ')
        require(int(frame) < int(rf) < stop and int(frame) < int(cf) < stop, 'response outside the request interval')
        qers = json.loads((root / f'qer-{label}.json').read_text())
        q, = [q for q in qers if q['QFI'] == 0 and q['PDRIDs'] and q['MBR']['UL_Kbps'] == q['MBR']['DL_Kbps'] == bps // 1000]
        identity = (q['SEID'], q['ID'])
        require(qer_identity == identity, 'AMBR update targeted a different QER')
        print(f'{bps // 1_000_000} Mbps UL/DL: NAS+NGAP request #{frame}, NGAP response #{rf}, NAS complete #{cf}, session {session}, SEID/QER {identity}')
    sample = json.loads((root / 'regression.json').read_text())
    require(not sample.get('error') and sample['end']['sum_received']['seconds'] >= 49, 'incomplete receiver run')
    rows = [x['sum'] for x in sample['intervals'] if not x['sum']['sender'] and not x['sum']['omitted']]
    medians = [statistics.median(x['bits_per_second'] / 1e6 for x in rows if lo <= x['start'] < hi)
               for lo, hi in ((2, 8), (15, 25), (38, 47))]
    require(all(0.75 * expected < rate < 1.25 * expected for rate, expected in zip(medians, (20, 10, 1))), f'receiver Mbps {medians}')
    require(int((root / 'regression.after').read_text()) == 0, 'UDR still has quota after exhaustion')
    print('Receiver medians (Mbps):', ', '.join(f'{rate:.2f}' for rate in medians))


if __name__ == '__main__':
    verify(Path(sys.argv[1]))
