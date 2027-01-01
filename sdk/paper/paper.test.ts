import { describe, expect, it } from 'vitest'

import type { ClientResourceRef } from '@aptre/bldr-sdk/resource/client.js'
import {
  JobState,
  PrintProgress,
  PrintRequest,
} from '../../paper/printer/printer.pb.js'
import { PagePart } from '../../paper/scanner/scanner.pb.js'

import { PrinterHandle, ScannerHandle } from './paper.js'

type Bidi = (request: AsyncIterable<Uint8Array>) => AsyncIterable<Uint8Array>

/** fakeRef returns a resource whose every streaming call runs serve. */
function fakeRef(serve: Bidi): ClientResourceRef {
  const client = {
    bidirectionalStreamingRequest: (
      _service: string,
      _method: string,
      request: AsyncIterable<Uint8Array>,
    ) => serve(request),
    serverStreamingRequest: () => serve((async function* () {})()),
  }
  return { client } as unknown as ClientResourceRef
}

describe('PrinterHandle', () => {
  it('sends the document only once a Device is ready', async () => {
    // Answer the job after noting what arrived before the answer.
    const received: string[] = []
    const ref = fakeRef(async function* (request) {
      const messages = request[Symbol.asyncIterator]()
      const next = async () => {
        const message = await messages.next()
        if (message.done) return false
        received.push(PrintRequest.fromBinary(message.value).body?.case ?? '')
        return true
      }
      await next()
      received.push('ready')
      yield PrintProgress.toBinary({ state: JobState.READY })
      while (await next());
      yield PrintProgress.toBinary({ state: JobState.COMPLETED })
    })

    // Print a document of two pieces.
    const states: (JobState | undefined)[] = []
    const file = new Blob([new Uint8Array(300 * 1024)], {
      type: 'application/pdf',
    })
    for await (const progress of new PrinterHandle(ref).print(
      file,
      'a.pdf',
      {},
    )) {
      states.push(progress.state)
    }
    expect(received).toEqual(['job', 'ready', 'data', 'data'])
    expect(states).toEqual([JobState.READY, JobState.COMPLETED])
  })

  it('sends no document to a Device that refuses the job', async () => {
    let ended = false
    const ref = fakeRef(async function* (request) {
      const messages = request[Symbol.asyncIterator]()
      await messages.next()
      void messages.next().then((message) => (ended = !!message.done))
      yield* []
      throw new Error('no paper')
    })
    const print = async () => {
      for await (const _ of new PrinterHandle(ref).print(
        new Blob(['x']),
        'x',
        {},
      ));
    }
    await expect(print()).rejects.toThrow('no paper')
    await Promise.resolve()
    expect(ended).toBe(true)
  })
})

describe('ScannerHandle', () => {
  it('yields whole pages and refuses one cut short', async () => {
    // Send one page in two pieces, then half of another.
    const page = { body: { case: 'page', value: { dataSize: 4n } } } as const
    const data = {
      body: { case: 'data', value: new Uint8Array(2) },
    } as const
    const ref = fakeRef(async function* () {
      yield PagePart.toBinary({ body: { case: 'ready', value: true } })
      for (const part of [page, data, data, page, data]) {
        yield PagePart.toBinary(part)
      }
    })
    let pages = 0
    const scan = async () => {
      for await (const { jpeg } of new ScannerHandle(ref).scan({})) {
        expect(jpeg).toHaveLength(2)
        pages++
      }
    }
    await expect(scan()).rejects.toThrow('cut a page short')
    expect(pages).toBe(1)
  })
})
