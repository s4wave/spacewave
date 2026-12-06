# Nested KVM cloud VM helper

`os/ovh` holds a small helper (`prepare-guest.sh`) for preparing an isolated
hourly Debian cloud VM to run nested KVM QEMU checks without modifying the
host's bootloader or formatting physical disks.

All working files live under `/srv/spacewave-os/`. Pass the expected instance
UUID so the script refuses to run on the wrong host:

```sh
sudo sh prepare-guest.sh EXPECTED_INSTANCE_UUID
```

Never pass private keys or provider credentials in VM user-data, and delete the
VM through the provider once checks complete.
