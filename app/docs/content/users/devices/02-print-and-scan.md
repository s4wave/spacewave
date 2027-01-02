---
title: Print and Scan
section: devices
order: 2
summary: Use the printers and scanners near any Device in a Space.
---

A Device in a Space can share the printers and scanners it reaches. Everyone who
can edit the Space can then print and scan on them from anywhere.

Spacewave talks to printers over IPP and to scanners over eSCL, also sold as
AirPrint and AirScan. The Device needs no driver.

## Share a Device's printers and scanners

On the Device, run `spacewave printer find`, choose the Device and answer
**y** to **Share them**. Only the person at a computer can share what is near
it. In a script, pass `--share` instead.

This places a **Printers & Scanners** node on the Device in a Flowgraph of the
Space. To stop sharing, remove that node.

If a Mac finds nothing, open **System Settings**, **Privacy & Security**,
**Local Network** and turn on Spacewave.

## Add a printer or scanner

1. Open the Device and choose **Browse** next to **Printers & Scanners**.
2. Choose **Open** next to a machine. The Space now has it as an object.

One machine often appears twice, as a printer and as a scanner.

When several Devices share, each one that finds the same machine connects to it
by itself. The machine's page lists them under **Devices**. Spacewave uses the
best one that works: a machine that is ready first, then the nearest Device. If
that Device leaves, the next print or scan goes through another.

## Print

Open the printer, set the copies, sides and color, and choose **Print files**.
Files print one-sided at actual size unless you change that. **Sent** shows what
happens to each file, such as a printer that needs paper.

A printer on the network takes only the formats it knows. If it refuses a file,
add the printer to the Device's own print queues, which convert the file.

## Scan

1. Open the scanner, place a page face down on the glass and choose **Scan
   page 1**.
2. Repeat for each page. Under a page, scan it again or remove it.
3. Choose **Save PDF**.

For a stack of sheets, load the scanner's feeder and choose **Feeder**. One scan
then takes every sheet.

The pages exist only on this screen until you save them. Closing the page drops
them.

## From the command line

```sh
spacewave printer find
spacewave printer add
spacewave printer print --pages 1-2,5 --duplex report.pdf
spacewave scanner scan -o signed.pdf
```

`find` and `add` ask which Device to search, and `add` asks which machine to
add. To skip the questions, name them:
`spacewave printer add --device "Studio Mac" "Office printer"`.

`scanner scan` asks before each page. In a script, scan the first page with
`--one` and each further page with `--append`. `printer ls` and `scanner ls`
show the Devices that reach each machine.
