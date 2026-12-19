"""Run opt-in real guest capability probes (jq JSON transform, WireGuard live kernel) in QEMU.

Unlike /etc/spacewave-option-trace (which only checks revision identity on
fixture images), this driver executes real runtime checks inside the booted
QEMU guest:
- jq: feeds JSON into `jq -ce` and requires an exact transformed JSON output.
- wireguard: requires live kernel WireGuard confirmation via netlink interface
  create/delete (`ip link add/del dev wgprobe0 type wireguard`), loaded kernel
  module sysfs (`/sys/module/wireguard`), or loading the module into the
  running kernel (`modprobe wireguard` or `insmod` of the running kernel's
  `wireguard.ko`) followed by `/sys/module/wireguard` or netlink confirmation.
  Static file magic bytes alone are never accepted, so vermagic-mismatched or
  unloadable `.ko` files cannot pass.

A marker file alone can never satisfy these probes. Use --expect-fail (optionally
with --assert-marker) as a negative test proving that a fixture carrying only a
marker file fails the real capability probes.
"""

from __future__ import annotations

import argparse
import os
import shlex
import subprocess
import sys
from pathlib import Path

from kill_trial import Console, output

KNOWN_PROBES = ("jq", "wireguard")

# Real jq JSON transformation command: parses JSON, computes array length and
# arithmetic, and emits compact JSON matching the expected string exactly.
JQ_PROBE_CMD = (
    "if command -v jq >/dev/null 2>&1 "
    '&& out=$(printf \'{"board":"qemu","opts":["jq","wg"],"n":41}\\n\' '
    "| jq -ce '{board, count: (.opts | length), next: (.n + 1)}' 2>/dev/null) "
    ' && [ "$out" = \'{"board":"qemu","count":2,"next":42}\' ]; '
    "then echo CAPABILITY_JQ_OK; else echo CAPABILITY_JQ_FAIL; fi"
)

# Real WireGuard probe: requires live kernel confirmation via netlink interface
# create/delete, loaded /sys/module/wireguard, or successfully loading the
# running kernel's module via modprobe/insmod and confirming live kernel state.
# Static file existence or ELF magic bytes alone cannot pass.
WIREGUARD_PROBE_CMD = (
    "wg_ok=''; "
    "if command -v ip >/dev/null 2>&1 "
    "&& ip link add dev wgprobe0 type wireguard 2>/dev/null "
    "&& ip link del dev wgprobe0 2>/dev/null; then wg_ok=netlink; "
    "elif [ -d /sys/module/wireguard ]; then wg_ok=sysfs; "
    "elif command -v modprobe >/dev/null 2>&1 && modprobe wireguard 2>/dev/null "
    "&& ([ -d /sys/module/wireguard ] || (command -v ip >/dev/null 2>&1 "
    "&& ip link add dev wgprobe0 type wireguard 2>/dev/null "
    "&& ip link del dev wgprobe0 2>/dev/null)); then wg_ok=modprobe; "
    'elif command -v insmod >/dev/null 2>&1 && [ -d "/lib/modules/$(uname -r)" ]; then '
    "  for mod in $(find \"/lib/modules/$(uname -r)\" -type f -name 'wireguard.ko' 2>/dev/null); do "
    '    if insmod "$mod" 2>/dev/null && ([ -d /sys/module/wireguard ] '
    "      || (command -v ip >/dev/null 2>&1 && ip link add dev wgprobe0 type wireguard 2>/dev/null "
    "      && ip link del dev wgprobe0 2>/dev/null)); then wg_ok=insmod; break; fi; "
    "  done; "
    "fi; "
    'if [ -n "$wg_ok" ]; then echo "CAPABILITY_WIREGUARD_OK method=$wg_ok"; '
    "else echo CAPABILITY_WIREGUARD_FAIL; fi"
)

PROBE_COMMANDS = {
    "jq": JQ_PROBE_CMD,
    "wireguard": WIREGUARD_PROBE_CMD,
}

PROBE_PATTERNS = {
    "jq": output(r"(CAPABILITY_JQ_OK|CAPABILITY_JQ_FAIL)"),
    "wireguard": output(
        r"(CAPABILITY_WIREGUARD_OK method=\S+|CAPABILITY_WIREGUARD_FAIL)"
    ),
}


def note(message: str) -> None:
    """Print a driver line beside the guest's console."""
    print(f"capability-probe: {message}", flush=True)


def parse_probes(raw: str) -> list[str]:
    """Parse and validate a comma-separated list of real guest probes."""
    probes = [p.strip().lower() for p in raw.split(",") if p.strip()]
    if not probes:
        raise ValueError("at least one capability probe is required")
    unknown = [p for p in probes if p not in PROBE_COMMANDS]
    if unknown:
        raise ValueError(
            f"unknown capability probe(s) {unknown}; supported: {list(KNOWN_PROBES)}"
        )
    seen: list[str] = []
    for p in probes:
        if p not in seen:
            seen.append(p)
    return seen


def assert_marker(console: Console, expected: str) -> None:
    """Confirm the revision-identity marker file holds expected inside the guest."""
    start = len(console.lines)
    quoted = shlex.quote(expected)
    console.send(
        f'if [ "$(cat /etc/spacewave-option-trace 2>/dev/null)" = {quoted} ]; '
        "then echo MARKER_PRESENT; else echo MARKER_ABSENT; fi"
    )
    line = console.wait(output(r"(MARKER_PRESENT|MARKER_ABSENT)"), 60, start)
    if not line.rstrip().endswith("MARKER_PRESENT"):
        raise RuntimeError(
            f"expected revision marker {expected!r} in /etc/spacewave-option-trace"
        )
    note(f"confirmed revision marker present: {expected}")


def run_probe(console: Console, name: str) -> tuple[bool, str]:
    """Execute one real capability probe inside the running QEMU guest."""
    start = len(console.lines)
    console.send(PROBE_COMMANDS[name])
    line = console.wait(PROBE_PATTERNS[name], 60, start).rstrip()
    ok = f"CAPABILITY_{name.upper()}_OK" in line
    note(f"probe {name}: {'PASS' if ok else 'FAIL'} ({line})")
    return ok, line


def main() -> int:
    """Boot the disk in QEMU, execute the requested real probes, and power off."""
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ["kernel", "initramfs", "disk"]:
        parser.add_argument("--" + name, required=True, type=Path)
    parser.add_argument("--accel", choices=["kvm", "tcg"], default="kvm")
    parser.add_argument(
        "--require",
        required=True,
        help="comma-separated real guest probes to execute (jq,wireguard)",
    )
    parser.add_argument(
        "--assert-marker",
        default="",
        help="optional expected /etc/spacewave-option-trace value (for negative tests proving marker alone cannot pass)",
    )
    parser.add_argument(
        "--expect-fail",
        action="store_true",
        help="negative test mode: succeed only when every requested real probe fails",
    )
    arguments = parser.parse_args()
    if not os.access(arguments.disk, os.W_OK):
        parser.error(f"the disk must be writable: {arguments.disk}")
    try:
        probes = parse_probes(arguments.require)
    except ValueError as err:
        parser.error(str(err))

    console: Console | None = None
    try:
        console = Console(arguments)
        if arguments.assert_marker:
            assert_marker(console, arguments.assert_marker)
        results = {name: run_probe(console, name) for name in probes}
        console.poweroff()

        passed = [name for name, (ok, _) in results.items() if ok]
        failed = [name for name, (ok, _) in results.items() if not ok]
        if arguments.expect_fail:
            if passed:
                raise RuntimeError(
                    f"negative test failed: probe(s) unexpectedly passed on fixture: {passed}"
                )
            note(
                f"CAPABILITY_PROBE_NEGATIVE_PASS failed_as_expected={','.join(failed)}"
            )
            return 0
        if failed:
            raise RuntimeError(
                f"real guest capability probe(s) failed: {','.join(failed)}"
            )
    except (RuntimeError, OSError, subprocess.TimeoutExpired) as err:
        note(f"FAILED: {err}")
        if console is not None and console.process.poll() is None:
            console.process.kill()
        return 1
    note(f"CAPABILITY_PROBE_PASS verified={','.join(probes)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
