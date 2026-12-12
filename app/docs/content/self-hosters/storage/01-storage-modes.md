---
title: Storage Modes
section: storage
order: 1
summary: Know which disk or account holds each Space, and who backs it up.
---

To plan a backup, find out where Spacewave writes the data. The browser uses
its own storage. The desktop app and background service use a directory on
disk. Spacewave Cloud backs up the Spaces you store there.

## Browser storage

Work started in a browser without an account is stored in that browser. There
is nothing to set up, and nothing you can back up from outside the browser. The
browser may clear it when disk space runs low.

Use browser storage to try Spacewave. Do not leave anything there that you
would miss.

## A state directory on disk

The desktop app keeps its data in a state directory. You can choose where it
is, back it up, and copy it. In this mode, ordinary disk backups work as you
expect.

The desktop app can also add an existing `.spacewave` state directory with
**Open a local state root**. Opening a single `.s4wave` file is not available in the app
yet.

## The background service

`spacewave serve` chooses a state directory from its flags and environment:

- `--state-path` or `-s`;
- otherwise `SPACEWAVE_STATE_PATH`, `SPACEWAVE_DATA_DIR`, or `BLDR_STATE_PATH`;
- otherwise `~/.spacewave` on Linux and macOS, or a `spacewave` directory in
  the user configuration directory on other systems.

Inside the state directory, `spacewave.sock` lets commands reach the running
service. Back up the entire directory to preserve your data.

## Spacewave Cloud

Spacewave Cloud is Spacewave's hosted service. It stores your data encrypted
and adds sync between devices, backup, and shared Spaces. Space usage figures
come from wherever the data is stored. They appear for Cloud and may not appear
for other storage.

## What a backup key is not

Use a backup key to regain access to your account. To restore the contents of
your Spaces, you need a backup of the state directory or the copy that
Spacewave Cloud keeps for you.
