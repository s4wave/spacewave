---
title: Run the Background Service
section: operations
order: 1
summary: Run the background service, choose its directory, control when it stops, and replace it with a new copy.
---

The desktop app and the `spacewave` command use the same background service,
called the daemon. It manages the data in your state directory. When you
upgrade Spacewave, you can replace the running daemon without moving your
data.

Both the app and the command connect to the daemon through `spacewave.sock`,
a Unix socket in the state directory you're using.

## Choose the directory

Pass `--state-path`, or set `SPACEWAVE_STATE_PATH`, to use a specific state
directory. Commands then look for the socket inside it and start the service if
none is running. [Storage Modes](/docs/self-hosters/storage/storage-modes)
lists every way the directory is chosen.

Pass `--socket-path`, or set `SPACEWAVE_SOCKET_PATH`, to reach one exact socket.
In this form the command connects to what is there and never starts a service.

If a service crashed and left its socket behind, the next start removes the
stale socket. A crash does not block the next run.

## Start the service

```sh
spacewave serve
```

`serve` creates the state directory if needed and binds the socket with
restricted permissions. It removes the socket when it exits.

Only one service can write to a state directory at a time. If another process
holds the directory, `serve` fails with an error that names it.

## Control when it stops

The daemon starts its idle timer when the last client disconnects, whether
that's the desktop app, a command or another client. Once the timer expires,
the daemon stops.

If you started a web listener with `spacewave web --background`, the daemon
stays up as long as that listener is open. It counts as a client.

```sh
spacewave serve --idle-timeout 5m
spacewave serve --idle-timeout 0
```

The default is 30 seconds. You can also set `SPACEWAVE_DAEMON_IDLE_TIMEOUT`. A
value of `0` turns off idle shutdown, so the service runs until you stop it.

```sh
spacewave stop
```

`stop` asks the running service to shut down. If no service is running, it
says so.

## Replace a running service

```sh
spacewave serve --takeover
```

Use `--takeover` after installing a new version if the previous version is
still running. The new process asks the process using the socket to shut down,
then takes its place.

If the desktop app is using the socket, it asks you to approve the handover.
If you decline, `serve --takeover` exits with an error. To try again, quit
the desktop app first or approve the prompt next time.

While another process has control, you can't run local actions in the
desktop app. Use the banner in the app to take control back.

## Browser access

`spacewave web` serves this machine's Spacewave at a local address for a
browser. See [Networking and Browser
Access](/docs/self-hosters/operations/networking-and-web-listeners).
