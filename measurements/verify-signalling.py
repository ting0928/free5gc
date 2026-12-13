import argparse
import csv
import json
import subprocess
from pathlib import Path

from analyze import (LEGACY_WINDOWS, MIN_SAMPLES, add_profile_args, change_windows, expected_steps, iperf_finished,
                     rate_text, receiver_medians, receiver_samples, window_text)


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


def verify(root, steps, config):
    """steps are (label, ul_kbps, dl_kbps); config is the PCF configuration they come from, None for
    an archived run."""
    pcap = root / 'regression.pcap'
    ids = ['ngap.AMF_UE_NGAP_ID', 'ngap.RAN_UE_NGAP_ID']
    nas = ['nas-5gs.proc_trans_id', 'nas-5gs.pdu_session_id']
    req = packets(pcap, 'ngap.PDUSessionResourceModifyRequest_element && nas-5gs.sm.message_type == 0xcb',
                  ['frame.number', *ids, 'ngap.pDUSessionID', *nas,
                   'ngap.pDUSessionAggregateMaximumBitRateUL', 'ngap.pDUSessionAggregateMaximumBitRateDL',
                   'nas-5gs.sm.unit_for_session_ambr_ul', 'nas-5gs.sm.session_ambr_ul',
                   'nas-5gs.sm.unit_for_session_ambr_dl', 'nas-5gs.sm.session_ambr_dl', 'frame.time_epoch'])
    responses = packets(pcap, 'ngap.PDUSessionResourceModifyResponse_element && ngap.PDUSessionResourceModifyResponseTransfer_element',
                        ['frame.number', *ids, 'ngap.pDUSessionID'])
    completes = packets(pcap, 'nas-5gs.sm.message_type == 0xcc', ['frame.number', *ids, *nas])
    require(len(req) == len(responses) == len(completes) == len(steps),
            f'expected {len(steps)} changes, got {len(req)} commands, {len(responses)} NGAP successes, {len(completes)} NAS completes')
    require(all(r[1:4] == req[0][1:4] for r in req), 'UE or session changed between steps')
    initial = json.loads((root / 'qer-before.json').read_text())
    first, = [q for q in initial if q['QFI'] == 0 and q['PDRIDs']]
    qer_identity = (first['SEID'], first['ID'])
    for i, (label, ul_kbps, dl_kbps) in enumerate(steps):
        frame, amf, ran, session, pti, nas_session, ng_ul, ng_dl, u_unit, ul, d_unit, dl, _ = req[i]
        require(amf and ran and session and pti == '0' and set(nas_session.split(',')) == {session}, f'wrong IDs in frame {frame}: {req[i]}')
        require(int(ng_ul) == nas_bps(u_unit, ul) and int(ng_dl) == nas_bps(d_unit, dl), f'NGAP and NAS AMBR differ in frame {frame}: {req[i]}')
        require((int(ng_ul) // 1000, int(ng_dl) // 1000) == (ul_kbps, dl_kbps),
                f'wrong AMBR in frame {frame}, expected UL {ul_kbps} / DL {dl_kbps} kbps: {req[i]}')
        rf, *target = responses[i]; cf, ca, cr, cp, cs = completes[i]
        stop = int(req[i + 1][0]) if i + 1 < len(req) else float('inf')
        require(target == [amf, ran, session] and [ca, cr, cp] == [amf, ran, pti] and set(cs.split(',')) == {session}, 'response identifiers differ')
        require(int(frame) < int(rf) < stop and int(frame) < int(cf) < stop, 'response outside the request interval')
        qers = json.loads((root / f'qer-{label}.json').read_text())
        found = [q for q in qers if q['QFI'] == 0 and q['PDRIDs'] and (q['MBR']['UL_Kbps'], q['MBR']['DL_Kbps']) == (ul_kbps, dl_kbps)]
        require(len(found) == 1, f'qer-{label}.json has no Session-AMBR QER of UL {ul_kbps} / DL {dl_kbps} kbps')
        identity = (found[0]['SEID'], found[0]['ID'])
        require(qer_identity == identity, 'AMBR update targeted a different QER')
        print(f'{rate_text(ul_kbps, dl_kbps)}: NAS+NGAP request #{frame}, NGAP response #{rf}, NAS complete #{cf}, session {session}, SEID/QER {identity}')
    sample = json.loads((root / 'regression.json').read_text())
    require(iperf_finished(sample), 'incomplete receiver run')
    # The receiver gets what iperf3 offers, unless the Session-AMBR in force is lower.
    offer = sample['start']['test_start']['target_bitrate']
    expected = [min(offer, kbps * 1000) / 1e6 for kbps in [first['MBR']['DL_Kbps'], *(dl for _, _, dl in steps)]]
    windows = LEGACY_WINDOWS if config is None else change_windows(sample, [float(r[-1]) for r in req])
    medians = receiver_medians(receiver_samples(sample), windows)
    for (lo, hi), rate in zip(windows, medians):
        if rate is None:
            print(f'Receiver {window_text(lo, hi)}: fewer than {MIN_SAMPLES} intervals between changes, not checked')
    require(all(rate is None or 0.75 * want < rate < 1.25 * want for rate, want in zip(medians, expected)),
            f'receiver Mbps {medians}, expected {expected}')
    last = int((root / f'remaining-{steps[-1][0]}.txt').read_text())
    after = int((root / 'regression.after').read_text())
    require(0 <= after <= last, f'UDR has {after} bytes after release, more than the {last} left at the last step')
    print('Receiver medians (Mbps):', ', '.join('n/a' if rate is None else f'{rate:.2f}' for rate in medians))


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description='Check the Session-AMBR changes of one demo run: NAS, NGAP, the UPF QER and the receiver rate')
    parser.add_argument('run', type=Path, help='run directory, the Evidence: line of demo.sh')
    add_profile_args(parser)
    args = parser.parse_args()
    steps, config = expected_steps(args.run, args)
    if config is not None:
        print(f'Expected QER steps from {config}: ' + ', '.join(f'{label} {rate_text(ul, dl)}' for label, ul, dl in steps))
    verify(args.run, steps, config)
