#!/bin/sh
# Run existing disposable fixtures only. QEMU owns terminal setup and restoration.
set -eu

if [ "$#" -ne 3 ]; then
    echo "usage: sh os/qemu/run-console.sh KERNEL INITRAMFS BTRFS-DISK" >&2
    exit 2
fi
if [ ! -t 0 ] || [ ! -t 1 ]; then
    echo "run-console: attach a terminal (or PTY); Ctrl-a x must remain reachable" >&2
    exit 2
fi
kernel=$1
initramfs=$2
disk=$3
for input in "$kernel" "$initramfs" "$disk"; do
    if [ ! -f "$input" ] || [ ! -r "$input" ]; then
        echo "run-console: expected an existing readable regular file: $input" >&2
        exit 2
    fi
done
case "$disk" in
    *,*) echo "run-console: the disk path must not contain a comma" >&2; exit 2 ;;
esac
if [ ! -w "$disk" ]; then
    echo "run-console: the disposable disk must be writable: $disk" >&2
    exit 2
fi
accel=${ACCEL:-kvm}
case "$accel" in
    kvm|tcg) ;;
    *) echo "run-console: ACCEL must be kvm or tcg" >&2; exit 2 ;;
esac
cpu=host
if [ "$accel" = tcg ]; then cpu=max; fi
native=${NATIVE_BENCH:-0}
case "$native" in
    0|1) ;;
    *) echo "run-console: NATIVE_BENCH must be 0 or 1" >&2; exit 2 ;;
esac

echo "Console: Ctrl-C stops the guest through forge/sandbox/kvmqemu."
echo "Graceful shutdown: finish jobs, then run poweroff (or sync; exit)."
# Route standalone QEMU launches through the unified forge/sandbox/kvmqemu
# adapter (os/cmd/spacewave-qemu) so Spacewave has one QEMU lifecycle owner.
repo_root=$(cd "$(dirname "$0")/../.." && pwd)
extra_args="GOMAXPROCS=1 SPACEWAVE_OS_NATIVE_BENCH=$native"
if command -v spacewave-qemu >/dev/null 2>&1; then
    exec spacewave-qemu \
        --qemu "${QEMU:-}" \
        --accel "$accel" \
        --kernel "$kernel" \
        --initramfs "$initramfs" \
        --disk "$disk" \
        --extra-kernel-args "$extra_args"
fi
exec go -C "$repo_root" run ./os/cmd/spacewave-qemu \
    --qemu "${QEMU:-}" \
    --accel "$accel" \
    --kernel "$kernel" \
    --initramfs "$initramfs" \
    --disk "$disk" \
    --extra-kernel-args "$extra_args"
