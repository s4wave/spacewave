---
title: Choose How to Run Spacewave
section: start
order: 1
summary: Pick a browser, the desktop app, a background service, or Spacewave Cloud by deciding who holds the data.
---

If you manage your own backups, choose a setup that keeps your Spaces in a
directory you can back up. If you want Spacewave to handle backups, use
Spacewave Cloud.

You can try Spacewave in a browser before you decide.

## In a browser

A browser is the quickest start and needs no install. Your Spaces are stored in
that browser's storage on this machine.

Browsers clear their own storage when disk space runs low, and they do not ask
first. Use a browser to try Spacewave, never as the only copy of anything.

## In the desktop app

The desktop app stores your accounts and Spaces in a folder on disk called
the state directory. If you already have a `.spacewave` state directory, you
can open it in the app.

Choose the desktop app if you want to keep that directory on a filesystem
you control and include it in your regular backups.

## As a background service

```sh
spacewave serve
```

`spacewave serve` runs Spacewave as a background service, also called a
daemon. It listens on a Unix socket named `spacewave.sock` inside the state
directory. Other `spacewave` commands connect to that socket. If no service is
running, they start one.

By default the state directory is `~/.spacewave` on Linux and macOS. [Run the
Background Service](/docs/self-hosters/operations/upgrades-and-daemons) covers
flags, shutdown, and replacing a running service.

## Reachable from a browser

```sh
spacewave web
```

`spacewave web` serves the Spacewave running on this machine at a local address
that you open in a browser on the same machine. [Networking and Browser
Access](/docs/self-hosters/operations/networking-and-web-listeners) explains
its options.

## In Spacewave Cloud

Spacewave Cloud is Spacewave's hosted service. It holds the data for you and
adds encrypted storage, sync between devices, backup, shared Spaces, and
billing. Signing in to Cloud does not move anything by itself. Work you created
locally stays your responsibility until you transfer it to Cloud.
