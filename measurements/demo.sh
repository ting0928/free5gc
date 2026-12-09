#!/usr/bin/env bash
set -euo pipefail
umask 077
if (( $# != 5 || EUID == 0 )); then
    echo 'Usage (as lab user): bash demo.sh CORE_DIR RAN_DIR GTP5G_TUNNEL SOURCE_NETNS OUTPUT_PARENT' >&2
    exit 2
fi
core=$(realpath "$1"); ran=$(realpath "$2"); qer=$(realpath "$3"); source_ns=$4
scripts=$(cd "$(dirname "$0")" && pwd)
limit=${LIMIT_BYTES:-52428800}
[[ $limit =~ ^[1-9][0-9]{0,14}$ ]] || { echo 'LIMIT_BYTES must be a positive integer of at most 15 digits' >&2; exit 2; }
seconds=${TRAFFIC_SECONDS:-50}
[[ $seconds =~ ^(0|[1-9][0-9]{0,4})$ ]] && (( seconds <= 86400 )) || { echo 'TRAFFIC_SECONDS must be 0 (until stopped) or 1-86400 seconds' >&2; exit 2; }
[[ -n $source_ns && $source_ns != */* && -x $qer && -x $ran/build/free-ran-ue ]]
for nf in upf nrf amf smf udr pcf udm nssf ausf chf; do test -x "$core/bin/$nf"; done
sudo -n ip netns exec "$source_ns" true
grep -q 'QoS Enable: 1' /proc/gtp5g/qos
mkdir -p "$5"; out=$(mktemp -d "$(realpath "$5")/run.XXXXXXXX"); echo "Evidence: $out"
sandbox="$out/private"; mkdir "$sandbox"; cp -R "$core/config" "$core/cert" "$sandbox/"; cd "$sandbox"
console=${UMC_CONSOLE:-$scripts/console/umc-console}
if [[ -x $console ]]; then steps=$("$console" expect --pcfcfg config/pcfcfg.yaml)
else steps=$'mid 10000 10000\nlow 1000 1000'; fi
mapfile -t steps <<< "$steps"
if [[ ${SEED_FIXTURE:-0} == 1 ]]; then
    sed -i -E 's/^([[:space:]]*oauth:[[:space:]]*)true/\1false/' config/nrfcfg.yaml
    grep -Eq '^[[:space:]]*oauth:[[:space:]]*false' config/nrfcfg.yaml
fi
tag=umc-${out##*.}; c=$tag-core; g=$tag-ran; u=$tag-ue; namespaces=()
net(){ sudo -n ip netns exec "$c" "$@"; }
ns_signal(){
    local namespace=$1 signal=$2 name=$3 pid
    for pid in $(sudo -n ip netns pids "$namespace"); do
        if [[ $(cat "/proc/$pid/comm" 2>/dev/null) == "$name" ]]; then sudo -n kill -"$signal" "$pid" 2>/dev/null || :; fi
    done
}
cleanup(){
    local n pid
    for n in "${namespaces[@]}"; do
        for pid in $(sudo -n ip netns pids "$n"); do sudo -n kill -TERM "$pid" 2>/dev/null || :; done
    done
    for n in "${namespaces[@]}"; do sudo -n ip netns del "$n"; done
}
trap cleanup EXIT
trap 'exit 130' INT TERM
for n in "$c" "$g" "$u"; do sudo -n ip netns add "$n"; namespaces+=("$n"); sudo -n ip -n "$n" link set lo up; done
sudo -n ip link add umcN2 netns "$c" type veth peer name umcGnb netns "$g"
sudo -n ip link add umcRadio netns "$g" type veth peer name umcUe netns "$u"
for spec in "$c umcN2 10.0.1.1" "$g umcGnb 10.0.1.2" "$g umcRadio 10.0.2.1" "$u umcUe 10.0.2.2"; do
    read -r n dev addr <<< "$spec"; sudo -n ip -n "$n" addr add "$addr/24" dev "$dev"; sudo -n ip -n "$n" link set "$dev" up
done
sudo -n ip -n "$g" route add default via 10.0.1.1; sudo -n ip -n "$u" route add default via 10.0.2.1
net sysctl -qw net.ipv4.ip_forward=1
mkdir db; net runuser -u "$(id -un)" -- mongod --nounixsocket --dbpath "$sandbox/db" --logpath "$sandbox/mongod.log" --fork --bind_ip 127.0.0.1 --wiredTigerCacheSizeGB 0.25
sub=imsi-208930000000001
for coll in subscriptionData.authenticationData.authenticationSubscription subscriptionData.provisionedData.{amData,smData,smfSelectionSubscriptionData} subscriptionData.identityData policyData.ues.{amData,smData,flowRule,qosFlow,chargingData}; do
    query=$(jq -nc --arg id "$sub" '{ueId:$id}'); if [[ $coll == policyData.ues.chargingData ]]; then query=$(jq -c '. + {ratingGroup: {"$exists": false}}' <<< "$query"); fi
    sudo -n ip netns exec "$source_ns" mongodump --quiet --db free5gc --collection "$coll" --query "$query" --archive | net mongorestore --quiet --archive
done
store(){ net mongosh free5gc --quiet --eval "$1"; }
remaining(){ store 'const d=db.getCollection("policyData.ues.smData.usageMonData").findOne({ueId:"imsi-208930000000001",limitId:"umc-limit-1"}); if(!d?.allowedUsage) quit(2); print(Number(d.allowedUsage.totalVolume||0))'; }
wait_log(){
    for _ in {1..120}; do if grep -Eiq "$2" "$1" 2>/dev/null; then return 0; fi; sleep .25; done
    echo "Timed out waiting for $2 in $1" >&2; return 1
}
net "$core/bin/upf" -c config/upfcfg.yaml > upf.log 2>&1 &
for nf in nrf amf smf udr pcf udm nssf ausf chf; do
    net runuser -u "$(id -un)" -- env -u SUDO_USER -u SUDO_UID -u SUDO_GID GIN_MODE=release "$core/bin/$nf" -c "config/${nf}cfg.yaml" > "$nf.log" 2>&1 & sleep .2
done
wait_log upf.log handleAssociationSetupRequest
if [[ ${SEED_FIXTURE:-0} == 1 ]]; then
    wait_log udr.log 'register.*success|start SBI server|listen on 127.0.0.4'
    for _ in 1 2; do
        sudo -n env LIMIT_BYTES="$limit" CORE_NS="$c" UDR_AUTH_MODE=oauth-off UDR_LAB_ONLY=1 bash "$scripts/seed-quota.sh" >> "$out/seed.log"
    done
    if [[ ${MONTHLY_FIXTURE:-0} == 1 ]]; then
        store 'const now=new Date(), first=new Date(Date.UTC(now.getUTCFullYear(),now.getUTCMonth()-2,1));
            const past=new Date(Date.UTC(now.getUTCFullYear(),now.getUTCMonth(),1));
            db.getCollection("policyData.ues.smData").updateOne({ueId:"imsi-208930000000001"},{$set:{
                "umDataLimits.umc-limit-1.startDate":first.toISOString(),"umDataLimits.umc-limit-1.resetPeriod":{period:"MONTHLY"}}});
            const r=db.getCollection("policyData.ues.smData.usageMonData").updateOne({ueId:"imsi-208930000000001",limitId:"umc-limit-1"},
                {$set:{resetTime:past.toISOString(),"allowedUsage.totalVolume":Long(10)}});
            if(r.matchedCount!==1) quit(2); print("Previous period: 10 bytes, expired "+past.toISOString());' > "$out/monthly.txt"
    fi
fi
store 'const d=db.getCollection("policyData.ues.smData").findOne({ueId:"imsi-208930000000001"}); if(Number(d?.umDataLimits?.["umc-limit-1"]?.usageLimit?.totalVolume)!=='"$limit"') quit(2);' >/dev/null
net tcpdump -Z "$(id -un)" -i any -U -s0 -w "$sandbox/control.pcap" 'udp port 8805 or sctp port 38412' > capture.log 2>&1 & cap=$!
wait_log capture.log 'listening on'
sudo -n ip netns exec "$g" "$ran/build/free-ran-ue" gnb -c "$ran/config/gnb.yaml" > gnb.log 2>&1 &
wait_log gnb.log 'RAN data plane server started'
sudo -n ip netns exec "$u" "$ran/build/free-ran-ue" ue -c "$ran/config/ue.yaml" > ue.log 2>&1 &
wait_log ue.log 'PDU session establishment complete'
if [[ ${MONTHLY_FIXTURE:-0} == 1 ]]; then
    store 'const d=db.getCollection("policyData.ues.smData.usageMonData").findOne({ueId:"imsi-208930000000001",limitId:"umc-limit-1"});
        if(Number(d?.allowedUsage?.totalVolume)!=='"$limit"' || !(new Date(d.resetTime)>new Date())) quit(2);
        print("After policy creation: "+Number(d.allowedUsage.totalVolume)+" bytes, next reset "+new Date(d.resetTime).toISOString());' >> "$out/monthly.txt"
fi
for _ in {1..60}; do sudo -n ip -n "$u" -4 addr show ueTun0 2>/dev/null | grep -q 'inet ' && break; sleep .1; done
sudo -n ip -n "$u" link set ueTun0 mtu 1400
ueip=$(sudo -n ip -n "$u" -o -4 addr show ueTun0 | awk '{print $4}' | cut -d/ -f1)
net "$qer" list qer > "$out/qer-before.json"
net iperf3 -s -1 -B 10.0.1.1 -p 5273 > iperf-server.log 2>&1 &
for _ in {1..50}; do net ss -Hln 'sport = :5273' | grep -q . && break; sleep .1; done
net ss -Hln 'sport = :5273' | grep -q .
sudo -n ip netns exec "$u" iperf3 -c 10.0.1.1 -p 5273 -B "$ueip" -u -b 20M -l 1200 -t "$seconds" -R -J > "$out/regression.json" & traffic=$!
for point in "${steps[@]}"; do
    read -r label ul dl <<< "$point"; observed=false
    while kill -0 "$traffic" 2>/dev/null; do
        rules=$(net "$qer" list qer)
        if jq -e --argjson ul "$ul" --argjson dl "$dl" 'any(.[]; .QFI == 0 and .MBR.UL_Kbps == $ul and .MBR.DL_Kbps == $dl)' <<< "$rules" >/dev/null; then
            printf '%s\n' "$rules" > "$out/qer-$label.json"; remaining > "$out/remaining-$label.txt"; observed=true; break
        fi
        sleep .25
    done
    "$observed" || { echo "No UL $ul / DL $dl kbit/s kernel QER in $c" >&2; exit 1; }
done
# A stop file ends the traffic early; with sudo's use_pty, the background sudo commands read the
# terminal, so a key press cannot be relied on.
if (( seconds == 0 )); then echo "All ${#steps[@]} steps observed. Traffic keeps running; to stop it and finish the run: touch $(printf %q "$out/stop")" >&2; fi
stopped=false
while kill -0 "$traffic" 2>/dev/null; do
    if [[ -e $out/stop ]]; then ns_signal "$u" INT iperf3; stopped=true; break; fi
    sleep .5
done
wait "$traffic" || "$stopped"
jq -e --argjson stopped "$stopped" '(.error == null or ($stopped and (.error | startswith("interrupt - ")))) and .end.sum_received.bytes > 0' "$out/regression.json" >/dev/null
ns_signal "$u" INT free-ran-ue
wait_log pcf.log '204 .*POST.*/sm-policies/.*/delete'
remaining > "$out/regression.after"
ns_signal "$c" INT tcpdump; wait "$cap"
tshark -o nas-5gs.null_decipher:TRUE -r - -Y 'pfcp || ngap.procedureCode == 26 || nas-5gs.sm.message_type == 0xcc' -w - < "$sandbox/control.pcap" > "$out/regression.pcap"
grep -Ei 'UMC:|Session-AMBR' pcf.log smf.log > "$out/policy.log"
grep -Ei '204 .*PATCH.*/sm-data' udr.log > "$out/udr-patch.log"
grep -iE 'session[ -]AMBR|Modification Complete' ue.log gnb.log > "$out/terminal.log"
printf 'kernel=%s\ngtp5g=%s\nsrcversion=%s\n' "$(uname -r)" "$(cat /sys/module/gtp5g/version)" "$(cat /sys/module/gtp5g/srcversion)" > "$out/versions.txt"
sha256sum "$core/bin/smf" "$core/bin/pcf" "$ran/build/free-ran-ue" >> "$out/versions.txt"
echo "Finished. Private DB, configurations, and unfiltered logs remain under $sandbox. Do not publish them."
