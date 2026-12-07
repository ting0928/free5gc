#!/bin/sh
# Run as PID 1 in a disposable, diskless test guest with the candidate module.
set -eu
[ "$$" -eq 1 ] || { echo 'Refusing to touch a running host'; exit 2; }
export PATH=/bin
ip(){ /bin/ip "$@"; }
mount -t devtmpfs none /dev; mount -t proc none /proc; mount -t sysfs none /sys
trap 'poweroff -f' EXIT
insmod /udp_tunnel.ko; insmod /veth.ko; insmod /gtp5g.ko
echo 1 > /proc/gtp5g/qos
ip link set lo up; mkdir -p /run/netns /var; ln -s /run /var/run
ip netns add ran
r(){ ip netns exec ran "$@"; }
ip link add core type veth peer name radio netns ran
ip addr add 10.200.0.1/24 dev core; ip link set core up
r ip link set lo up; r ip addr add 10.200.0.2/24 dev radio; r ip link set radio up
ip addr add 60.60.1.10/32 dev lo
for a in 10 20; do r ip addr add "60.60.0.$a/32" dev lo; done
gtp5g-link add upf & r gtp5g-link add ran0 --ran &
for i in 1 2 3 4 5; do ip link show upf >/dev/null 2>&1 && r ip link show ran0 >/dev/null 2>&1 && break; sleep 1; done
ip link set upf up; r ip link set ran0 up
ip route add 60.60.0.0/24 dev upf; r ip route add 60.60.1.0/24 dev ran0
echo 1 > /proc/sys/net/ipv4/ip_forward
r /bin/sh -c 'echo 1 > /proc/sys/net/ipv4/ip_forward'
q(){ gtp5g-tunnel "$1" qer upf "1:$2" --mbr-ul "$3" --mbr-dl "$3" ${4:+--qfi} ${4:-}; }
q add 1 1200; q add 2 400 5; q add 3 1000 6
for i in 1 2; do
    addr=60.60.0.$((i * 10)); ul=$((i * 2 - 1)); dl=$((i * 2)); f=$((i + 1))
    gtp5g-tunnel add far upf 1:$ul --action 2
    gtp5g-tunnel add far upf 1:$dl --action 2 --hdr-creation 0 $((86 + i)) 10.200.0.2 2152
    gtp5g-tunnel add pdr upf 1:$ul --pcd 1 --hdr-rm 0 --ue-ipv4 "$addr" --f-teid $((77 + i)) 10.200.0.1 --far-id $ul --qer-id 1 --qer-id $f
    gtp5g-tunnel add pdr upf 1:$dl --pcd 2 --ue-ipv4 "$addr" --far-id $dl --qer-id $f --qer-id 1
    r gtp5g-tunnel add far ran0 $ul --action 2
    r gtp5g-tunnel add far ran0 $dl --action 2 --hdr-creation 0 $((77 + i)) 10.200.0.1 2152
    r gtp5g-tunnel add pdr ran0 $ul --pcd 1 --hdr-rm 0 --f-teid $((86 + i)) 10.200.0.2 --far-id $ul
    r gtp5g-tunnel add pdr ran0 $dl --pcd 2 --ue-ipv4 "$addr" --far-id $dl
    r iperf3 -s -D -J -B "$addr" -p $((5300+i))
done
flow(){
    iperf3 -c "60.60.0.$(($1*10))" -B 60.60.1.10 -p $((5300+$1)) --get-server-output --connect-timeout 3500 -u -b 2M -l 1000 -t 8 ${2:-} -J > "/tmp/flow$1.json" || {
        jq -r .error "/tmp/flow$1.json"; ip -s link show upf; r ip -s link show ran0; return 1
    }
}
rate(){
    jq -er 'if .error then error(.error) else
        (if .start.test_start.reverse == 1 then . else .server_output_json end) |
        [.intervals[].sum | select(.sender == false and .start >= 2 and .end <= 7.5)] |
        if length < 4 then error("missing steady receiver intervals")
        else (map(.bytes)|add)*8/(map(.seconds)|add)/1000 end end' "/tmp/flow$1.json"
}
for i in 1 2; do
    flow "$i"; b=$(rate "$i"); echo "individual QFI $((4+i)): $b kbit/s"
    awk -v i="$i" -v b="$b" 'BEGIN {cap=(i==1?400:1000);exit !(b>cap*.8 && b<cap*1.1)}'
done
for direction in DL UL; do
    echo "Measuring simultaneous flows: $direction"
    reverse=''; [ "$direction" != UL ] || reverse=-R
    flow 1 "$reverse" & a=$!; flow 2 "$reverse" & b=$!; wait "$a"; wait "$b"
    a=$(rate 1); b=$(rate 2); echo "two flows $direction: QFI5=$a QFI6=$b kbit/s"
    awk -v a="$a" -v b="$b" 'BEGIN {exit !(a>100 && a<430 && b>500 && b<1070 && a+b>1050 && a+b<1284)}'
done
q mod 1 700
flow 2; b=$(rate 2); echo "updated Session-AMBR DL: QFI6=$b kbit/s"
awk -v b="$b" 'BEGIN {exit !(b>600 && b<749)}'
gtp5g-tunnel delete qer upf 1:2
flow 1; a=$(rate 1); echo "removed flow MBR DL: remaining session cap=$a kbit/s"
awk -v a="$a" 'BEGIN {exit !(a>600 && a<749)}'
echo 'DUAL_FLOW_PASS'
