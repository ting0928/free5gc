#!/bin/sh
set -eu
[ "$$" -eq 1 ] || { echo 'TIME_METER_REFUSED expected guest PID 1' >&2; exit 2; }
export PATH=/bin
ip() { /bin/ip "$@"; }

mount -t proc none /proc
ram_root=no
while read -r id parent device root target rest; do
    [ "$target" = / ] || continue
    case "$rest" in
        *' - rootfs '*|*' - ramfs '*|*' - tmpfs '*) ram_root=yes ;;
    esac
done < /proc/self/mountinfo
[ "$ram_root" = yes ] || { echo 'TIME_METER_REFUSED expected initramfs root' >&2; exit 2; }
mount -t sysfs none /sys
for device in /sys/block/*; do
    case "$device" in
        '/sys/block/*'|/sys/block/loop[0-9]*|/sys/block/ram[0-9]*) ;;
        *) echo "TIME_METER_REFUSED unexpected block device $device" >&2; exit 2 ;;
    esac
done
trap 'rc=$?; [ "$rc" -eq 0 ] || echo "TIME_METER_FAIL status=$rc"; poweroff -f' EXIT
mount -t devtmpfs none /dev
insmod /udp_tunnel.ko
insmod /veth.ko
insmod /gtp5g.ko
ip link set lo up
mkdir -p /run/netns /var
ln -s /run /var/run
ip netns add ran
r() { ip netns exec ran "$@"; }

ip link add core type veth peer name radio netns ran
ip addr add 10.200.0.1/24 dev core
ip link set core up
r ip link set lo up
r ip addr add 10.200.0.2/24 dev radio
r ip link set radio up
ip addr add 60.60.1.10/32 dev lo
r ip addr add 60.60.0.10/32 dev lo
r ip addr add 60.60.0.20/32 dev lo
gtp5g-link add upf &
r gtp5g-link add ran0 --ran &
for i in 1 2 3 4 5; do
    ip link show upf >/dev/null 2>&1 && r ip link show ran0 >/dev/null 2>&1 && break
    sleep 1
done
ip link set upf up
r ip link set ran0 up
ip route add 60.60.0.0/24 dev upf
r ip route add 60.60.1.0/24 dev ran0
echo 1 > /proc/sys/net/ipv4/ip_forward
r sh -c 'echo 1 > /proc/sys/net/ipv4/ip_forward'

gtp5g-tunnel add far upf 1:1 --action 2
gtp5g-tunnel add far upf 1:2 --action 2 --hdr-creation 0 87 10.200.0.2 2152
r gtp5g-tunnel add far ran0 1 --action 2
r gtp5g-tunnel add pdr ran0 1 --pcd 1 --hdr-rm 0 --f-teid 87 10.200.0.2 --far-id 1
r gtp5g-tunnel add far ran0 2 --action 2 --hdr-creation 0 79 10.200.0.1 2152
r gtp5g-tunnel add pdr ran0 2 --pcd 2 --ue-ipv4 60.60.0.20 --far-id 2

/bin/time-meter-witness
echo 'TIME_METER_PASS'
