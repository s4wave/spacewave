import type { ClientResourceRef } from '@aptre/bldr-sdk/resource/client.js'
import { Resource } from '@aptre/bldr-sdk/resource/resource.js'

import {
  JobState,
  type PrintProgress,
  type PrintRequest,
  type PrintSettings,
} from '../../paper/printer/printer.pb.js'
import type {
  Page,
  PagePart,
  ScanSettings,
} from '../../paper/scanner/scanner.pb.js'
import {
  PrinterResourceServiceClient,
  ScannerResourceServiceClient,
} from './paper_srpc.pb.js'
import type { WatchPrinterResponse, WatchScannerResponse } from './paper.pb.js'

export {
  ConnectionTypeID,
  CreatePrinterOpTypeID,
  CreateScannerOpTypeID,
  PrinterTypeID,
  ScannerTypeID,
} from './paper_typeid.pb.js'

// partSize is the size of one piece of a document.
const partSize = 256 * 1024

/** ScannedPage is one page with its JPEG in the pieces it arrived in. */
export interface ScannedPage {
  page: Page
  jpeg: Uint8Array<ArrayBuffer>[]
}

/**
 * machineKey returns the object key of a machine, where kind is "printer" or
 * "scanner". Everyone who adds it derives the same key from its UUID, so a
 * Space has it once.
 */
export function machineKey(kind: string, uuid: string): string {
  return `${kind}/${uuid}`
}

/** PrinterHandle uses the printer of one Printer object. */
export class PrinterHandle extends Resource {
  private service: PrinterResourceServiceClient

  constructor(resourceRef: ClientResourceRef) {
    super(resourceRef)
    this.service = new PrinterResourceServiceClient(resourceRef.client)
  }

  /** watch streams the Printer with every path to it, best first. */
  public watch(abortSignal?: AbortSignal): AsyncIterable<WatchPrinterResponse> {
    return this.service.WatchPrinter({}, abortSignal)
  }

  /**
   * print sends a document over the best path and reports the job until it
   * ends. Once a Device has the document, leaving does not cancel the job.
   */
  public async *print(
    document: Blob,
    name: string,
    settings: PrintSettings,
    abortSignal?: AbortSignal,
  ): AsyncIterable<PrintProgress> {
    // Send the document only once a Device is ready for it, since a Device
    // that refuses the job leaves it to the next.
    const ready = Promise.withResolvers<boolean>()
    async function* request(): AsyncGenerator<PrintRequest> {
      yield {
        body: {
          case: 'job',
          value: {
            name,
            documentFormat: document.type || 'application/octet-stream',
            documentSize: BigInt(document.size),
            settings,
          },
        },
      }
      if (!(await ready.promise)) return
      for (let at = 0; at < document.size; at += partSize) {
        // Read a piece only once the stream took the one before.
        // eslint-disable-next-line react-doctor/async-await-in-loop
        const part = await document.slice(at, at + partSize).arrayBuffer()
        yield { body: { case: 'data', value: new Uint8Array(part) } }
      }
    }

    // Report each change, and end the request with the call.
    try {
      for await (const progress of this.service.Print(request(), abortSignal)) {
        if (progress.state === JobState.READY) ready.resolve(true)
        yield progress
      }
    } finally {
      ready.resolve(false)
    }
  }
}

/** ScannerHandle uses the scanner of one Scanner object. */
export class ScannerHandle extends Resource {
  private service: ScannerResourceServiceClient

  constructor(resourceRef: ClientResourceRef) {
    super(resourceRef)
    this.service = new ScannerResourceServiceClient(resourceRef.client)
  }

  /** watch streams the Scanner with every path to it, best first. */
  public watch(abortSignal?: AbortSignal): AsyncIterable<WatchScannerResponse> {
    return this.service.WatchScanner({}, abortSignal)
  }

  /** scan scans over the best path and yields each page once it is whole. */
  public async *scan(
    settings: ScanSettings,
    abortSignal?: AbortSignal,
  ): AsyncIterable<ScannedPage> {
    let current: ScannedPage | undefined
    let missing = 0n
    for await (const { body } of this.service.Scan({ settings }, abortSignal)) {
      if (body?.case === 'page') {
        if (missing !== 0n) throw new Error('the scanner cut a page short')
        current = { page: body.value, jpeg: [] }
        missing = body.value.dataSize ?? 0n
      } else if (body?.case === 'data' && current) {
        current.jpeg.push(new Uint8Array(body.value))
        missing -= BigInt(body.value.length)
        if (missing === 0n) yield current
      }
    }
    if (missing !== 0n) throw new Error('the scanner cut a page short')
  }

  /** buildPdf joins pages into one PDF without contacting the scanner. */
  public async buildPdf(
    pages: ScannedPage[],
    abortSignal?: AbortSignal,
  ): Promise<Blob> {
    async function* request(): AsyncGenerator<PagePart> {
      for (const { page, jpeg } of pages) {
        yield { body: { case: 'page', value: page } }
        for (const value of jpeg) yield { body: { case: 'data', value } }
      }
    }
    const parts: Uint8Array<ArrayBuffer>[] = []
    for await (const { data } of this.service.BuildPdf(
      request(),
      abortSignal,
    )) {
      if (data) parts.push(new Uint8Array(data))
    }
    return new Blob(parts, { type: 'application/pdf' })
  }
}
