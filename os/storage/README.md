# Native ext4 and Btrfs loopback benchmark

`os/storage/compare.py` measures native ext4 vs. Btrfs loopback performance
(128 MiB sequential blob + 1,000 synced small files, cold and warm reads, and
unmount/reopen verification) as a baseline for Spacewave OS storage work.

Run only on an isolated Linux VM:

```sh
sudo python3 compare.py --isolated-vm
sudo python3 compare.py --isolated-vm --reopen /srv/spacewave-os/storage/compare-RESULT
```

Each run formats exclusive regular files under a fresh `compare-*` directory
and never touches block devices. Delete the `compare-RESULT` directory once
finished to reclaim ~6 GiB.
