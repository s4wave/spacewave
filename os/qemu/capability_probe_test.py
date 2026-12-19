"""Host-side unit and negative tests for os/qemu/capability_probe.py.

Verifies that real jq JSON transformation and WireGuard live-kernel probes
cannot be satisfied by /etc/spacewave-option-trace alone, by fake stubs, or
by static unloadable wireguard.ko ELF files without live kernel confirmation.
"""

from __future__ import annotations

import os
import shutil
import stat
import subprocess
import tempfile
import unittest
from pathlib import Path

from capability_probe import JQ_PROBE_CMD, WIREGUARD_PROBE_CMD, parse_probes


class CapabilityProbeTest(unittest.TestCase):
    """Test real capability probe parsing and negative/positive shell checks."""

    def test_parse_probes(self) -> None:
        self.assertEqual(parse_probes("jq,wireguard"), ["jq", "wireguard"])
        self.assertEqual(parse_probes(" JQ , wireguard , jq "), ["jq", "wireguard"])
        with self.assertRaises(ValueError):
            parse_probes("")
        with self.assertRaises(ValueError):
            parse_probes("jq,nonexistent")

    def test_jq_negative_marker_alone_and_fake_stub(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            # Plant the revision-identity marker file claiming jq is enabled.
            marker = root / "spacewave-option-trace"
            marker.write_text("BR2_PACKAGE_JQ=y;CONFIG_WIREGUARD=m\n")

            # Without jq on PATH, the real jq probe MUST fail even with the marker.
            empty_bin = root / "empty-bin"
            empty_bin.mkdir()
            env = {"PATH": str(empty_bin)}
            res = subprocess.run(
                ["/bin/sh", "-c", JQ_PROBE_CMD],
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.stdout.strip(), "CAPABILITY_JQ_FAIL")

            # A fake jq stub that prints wrong JSON MUST also fail.
            fake_bin = root / "fake-bin"
            fake_bin.mkdir()
            fake_jq = fake_bin / "jq"
            fake_jq.write_text("#!/bin/sh\necho '{\"fake\":true}'\n")
            fake_jq.chmod(fake_jq.stat().st_mode | stat.S_IXUSR)
            env = {"PATH": f"{fake_bin}:/usr/bin:/bin"}
            res = subprocess.run(
                ["/bin/sh", "-c", JQ_PROBE_CMD],
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.stdout.strip(), "CAPABILITY_JQ_FAIL")

            # A jq binary that performs the exact JSON transformation MUST pass.
            real_jq = shutil.which("jq")
            if real_jq is not None:
                res = subprocess.run(
                    ["/bin/sh", "-c", JQ_PROBE_CMD],
                    env=os.environ.copy(),
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertEqual(res.stdout.strip(), "CAPABILITY_JQ_OK")

    def test_wireguard_probe_requires_live_kernel_not_static_elf(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            krel = os.uname().release
            mod_dir = (
                root
                / "lib"
                / "modules"
                / krel
                / "kernel"
                / "drivers"
                / "net"
                / "wireguard"
            )
            mod_dir.mkdir(parents=True)
            # Even a wireguard.ko with valid ELF magic bytes MUST fail when it
            # is not loaded in the live kernel (no sysfs/netlink/modprobe/insmod).
            static_ko = mod_dir / "wireguard.ko"
            static_ko.write_bytes(b"\x7fELF\x02\x01\x01\x00" + b"\x00" * 56)

            sys_wg = root / "sys" / "module" / "wireguard"
            scoped_cmd = WIREGUARD_PROBE_CMD.replace(
                "/sys/module/wireguard", str(sys_wg)
            ).replace("/lib/modules", str(root / "lib" / "modules"))
            env = {"PATH": "/usr/bin:/bin"}
            res = subprocess.run(
                ["/bin/sh", "-c", scoped_cmd],
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.stdout.strip(), "CAPABILITY_WIREGUARD_FAIL")

            # Live kernel confirmation (/sys/module/wireguard present) passes.
            sys_wg.mkdir(parents=True)
            res = subprocess.run(
                ["/bin/sh", "-c", scoped_cmd],
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.stdout.strip(), "CAPABILITY_WIREGUARD_OK method=sysfs")


if __name__ == "__main__":
    unittest.main()
