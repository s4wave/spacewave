# Product

<!-- impeccable:product-schema 1 -->

## Platform

web

## Users

People use Spacewave in a browser, in the Electron desktop app or through a
daemon they host themselves. They organize files, notes, apps, devices and
workflows into Spaces. They can sync a Space across their own devices and
share it with people they invite.

Developers use the same tools to build apps and plugins. They need to inspect
the system while their code runs.

## Product Purpose

People should be able to work offline on their own computer without setting up
a server or creating an account. Spacewave encrypts their workspace and syncs
it directly between devices. People need to see where their data lives and
control how it moves.

## Positioning

Every Spacewave app runs locally. Users can inspect the Sessions and Spaces
the app uses, the directives on the controller bus and the plugins the host
loads. They can also see how the app connects to peers over bifrost and what
it keeps in the local block store.

## Operating Context

The app is a dense dark workbench: FlexLayout tabs, ObjectViewers, a bottom bar
of session-scoped status buttons, and overlays opened from that bar. Sessions
are addressed as `/u/<index>`. Live state flows from Go controllers through
streaming `Watch*` RPCs into React; the UI never polls.

## Capabilities and Constraints

- Runs in browsers (GoScript workers), Electron, and native daemons.
- Live system facts available to the UI: controllers, directives, plugin host
  instances, bifrost peers and links, session sync status and pack statistics,
  local block-store usage, browser storage estimate and persistence, launcher
  release and update state, plugin manifest recovery, boot and root-asset
  recovery reports, sessions, Spaces, tracked SDK resources, and UI state
  atoms.
- There is no log stream RPC yet; the UI must not show sample logs.
- Alpha software with no outside users; interfaces and stored data may change
  without migration.

## Brand Commitments

Spacewave by Aperture Robotics. Serious but not too serious, in the spirit of
Portal 2. Reliable, fast, sleek, customizable, understandable, state of the art.
Visual authority lives in `DESIGN.md`.

## Evidence on Hand

Real runtime data from the running app. No customers, benchmarks, or
testimonials may be invented.

## Product Principles

- The user owns the machine: show what is running and let them reach any layer.
- Truth over reassurance: every status reflects a live watch, never a guess.
- Plain language first, exact technical names one step deeper.
- Local-first: the system works and explains itself offline.

## Accessibility & Inclusion

Keyboard reachable navigation, reduced-motion support, and legible contrast on
the dark canvas.
