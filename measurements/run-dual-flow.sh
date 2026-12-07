#!/usr/bin/env bash
set -euo pipefail
if (( $# != 3 )); then echo 'Usage: bash run-dual-flow.sh GTP5G_SOURCE KERNEL_IMAGE OUTPUT_DIR' >&2; exit 2; fi
src=$(realpath "$1"); image=$(realpath "$2"); mkdir -p "$3"; out=$(realpath "$3"); tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
init=$(realpath "$(dirname "$0")/dual-flow.sh"); root=$tmp/root
mkdir -p "$root"/{bin,dev,proc,sys,tmp,run}
make -s -C "$src" -j2 > "$out/build.log" 2>&1
cp "$src/gtp5g.ko" "$root"; modinfo "$root/gtp5g.ko" > "$out/module.txt"
for m in udp_tunnel veth; do
    file=$(modinfo -n "$m"); case $file in *.zst) zstd -dc "$file";; *.xz) xz -dc "$file";; *) cat "$file";; esac > "$root/$m.ko"
done
copybin(){
    local p=$1 l
    cp -L --remove-destination "$p" "$root/bin/"
    while read -r l; do cp -L --parents "$l" "$root/"; done < <(ldd "$p" 2>/dev/null | grep -oE '/[^ ]+' || :)
}
copybin "$(command -v busybox)"; for n in sh mount insmod mkdir ln sleep awk poweroff; do ln -s busybox "$root/bin/$n"; done
for n in ip iperf3 jq gtp5g-link gtp5g-tunnel; do copybin "$(command -v "$n")"; done
cp -L --parents "$(ldconfig -p | awk '/libgcc_s.so.1 .*x86-64/ {path=$NF} END {print path}')" "$root/"
install -m 755 "$init" "$root/init"
(cd "$root"; find . -print0 | cpio --null -o -H newc --quiet | gzip -1 > "$tmp/initrd")
args=(); [[ -z ${QEMU_FIRMWARE:-} ]] || args+=(-L "$QEMU_FIRMWARE"); [[ -z ${QEMU_BIOS:-} ]] || args+=(-bios "$QEMU_BIOS")
timeout 150 "${QEMU:-qemu-system-x86_64}" "${args[@]}" -machine pc,accel=tcg -cpu max -m 512 -smp 2 -display none -serial stdio -nodefaults -no-reboot -kernel "$image" -initrd "$tmp/initrd" -append 'console=ttyS0 quiet panic=-1 rdinit=/init' | tee "$out/guest.log"
grep -q DUAL_FLOW_PASS "$out/guest.log"
