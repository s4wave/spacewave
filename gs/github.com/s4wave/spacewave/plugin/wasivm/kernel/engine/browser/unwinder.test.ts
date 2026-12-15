import { describe, expect, it } from 'vitest'

import {
  pageSize,
  UnwindBoundsError,
  Unwinder,
  unwindHeader,
  unwindRegion,
} from './unwinder.js'

// unwindGuest returns a module with one page of memory and Asyncify exports
// that do nothing, so a test plays the guest's part by writing the header of
// the unwind region itself.
function unwindGuest(): Uint8Array<ArrayBuffer> {
  // Declare the exports: the memory and the four functions.
  const entry = (name: string, kind: number, index: number): number[] => [
    name.length,
    ...new TextEncoder().encode(name),
    kind,
    index,
  ]
  const exports = [
    5,
    ...entry('memory', 2, 0),
    ...entry('asyncify_start_unwind', 0, 0),
    ...entry('asyncify_stop_unwind', 0, 1),
    ...entry('asyncify_start_rewind', 0, 2),
    ...entry('asyncify_stop_rewind', 0, 3),
  ]

  // Assemble the sections around them.
  const section = (id: number, ...payload: number[]): number[] => [
    id,
    payload.length,
    ...payload,
  ]
  return new Uint8Array([
    0,
    0x61,
    0x73,
    0x6d,
    1,
    0,
    0,
    0,
    ...section(1, 2, 0x60, 1, 0x7f, 0, 0x60, 0, 0),
    ...section(3, 4, 0, 1, 0, 1),
    ...section(5, 1, 0, 1),
    ...section(7, ...exports),
    ...section(10, 4, 2, 0, 0x0b, 2, 0, 0x0b, 2, 0, 0x0b, 2, 0, 0x0b),
  ])
}

// attach instantiates the guest, attaches an unwinder to it and leaves a page
// of guest memory past the region's end.
function attach(): {
  unwinder: Unwinder
  memory: WebAssembly.Memory
  limit: number
} {
  const instance = new WebAssembly.Instance(
    new WebAssembly.Module(unwindGuest()),
  )
  const memory = instance.exports.memory as WebAssembly.Memory
  const unwinder = Unwinder.attach(instance.exports, memory)
  if (!unwinder) {
    throw new Error('the guest has no Asyncify exports')
  }
  memory.grow(1)
  return { unwinder, memory, limit: unwinder.base + unwindRegion }
}

// header returns the view the Asyncify data header is read and written by.
function header(memory: WebAssembly.Memory): DataView {
  return new DataView(memory.buffer)
}

describe('Unwinder', () => {
  it('reserves the region past the guest pages', () => {
    const { unwinder, memory, limit } = attach()
    expect(unwinder.base).toBe(pageSize)
    expect(header(memory).getUint32(unwinder.base, true)).toBe(
      unwinder.base + unwindHeader,
    )
    expect(header(memory).getUint32(unwinder.base + 4, true)).toBe(limit)
  })

  it('attaches only to a guest with every Asyncify export', () => {
    const instance = new WebAssembly.Instance(
      new WebAssembly.Module(unwindGuest()),
    )
    const memory = instance.exports.memory as WebAssembly.Memory
    const partial = { ...instance.exports }
    delete partial.asyncify_stop_rewind
    expect(Unwinder.attach(partial, memory)).toBeNull()
    expect(memory.buffer.byteLength).toBe(pageSize)
  })

  it('starts an unwind from an empty region', () => {
    // Whatever the last unwind left, the next one starts at the header.
    const { unwinder, memory, limit } = attach()
    header(memory).setUint32(unwinder.base, limit, true)
    header(memory).setUint32(unwinder.base + 4, 0xffffffff, true)
    unwinder.startUnwind()
    expect(header(memory).getUint32(unwinder.base, true)).toBe(
      unwinder.base + unwindHeader,
    )
    expect(header(memory).getUint32(unwinder.base + 4, true)).toBe(limit)
  })

  it('copies out a stack that ends inside the region', () => {
    const { unwinder, memory } = attach()
    const start = unwinder.base + unwindHeader
    new Uint8Array(memory.buffer, start, 3).set([97, 98, 99])
    header(memory).setUint32(unwinder.base, start + 3, true)
    const stack = unwinder.stopUnwind()
    expect([...stack]).toEqual([97, 98, 99])

    // The copy is the caller's: the region serves the next unwind.
    new Uint8Array(memory.buffer, start, 3).fill(0)
    expect([...stack]).toEqual([97, 98, 99])
    expect(header(memory).getUint32(unwinder.base, true)).toBe(start)
  })

  it('takes a stack that fills the region', () => {
    const { unwinder, memory, limit } = attach()
    header(memory).setUint32(unwinder.base, limit, true)
    expect(unwinder.stopUnwind().length).toBe(unwindRegion - unwindHeader)
  })

  it('refuses a stack that ends outside the region', () => {
    // The guest writes the end, and memory outside the region is its own:
    // an end before the stack, past the region or past the memory.
    const { unwinder, memory, limit } = attach()
    const ends = [
      0,
      unwinder.base,
      unwinder.base + unwindHeader - 1,
      limit + 1,
      limit + pageSize,
      0xffffffff,
    ]
    for (const end of ends) {
      header(memory).setUint32(unwinder.base, end, true)
      expect(() => unwinder.stopUnwind(), `end ${end}`).toThrow(
        UnwindBoundsError,
      )
    }
  })

  it('loads a stack that fills the region', () => {
    const { unwinder, memory, limit } = attach()
    const full = new Uint8Array(unwindRegion - unwindHeader).fill(7)
    new Uint8Array(memory.buffer, limit, 4).fill(0x5a)
    unwinder.startRewind(full)
    expect(header(memory).getUint32(unwinder.base, true)).toBe(limit)
    expect(header(memory).getUint32(unwinder.base + 4, true)).toBe(limit)
    expect(new Uint8Array(memory.buffer)[limit - 1]).toBe(7)
    expect([...new Uint8Array(memory.buffer, limit, 4)]).toEqual([
      0x5a, 0x5a, 0x5a, 0x5a,
    ])
  })

  it('refuses a stack longer than the region', () => {
    // A longer stack would overwrite the memory past the region, which
    // holds the guest's own pages and the stacks of its other threads.
    const { unwinder, memory, limit } = attach()
    const start = unwinder.base + unwindHeader
    new Uint8Array(memory.buffer, limit, 4).fill(0x5a)
    const long = new Uint8Array(unwindRegion - unwindHeader + 1).fill(7)
    expect(() => unwinder.startRewind(long)).toThrow(UnwindBoundsError)
    expect(header(memory).getUint32(unwinder.base, true)).toBe(start)
    expect(new Uint8Array(memory.buffer)[start]).toBe(0)
    expect([...new Uint8Array(memory.buffer, limit, 4)]).toEqual([
      0x5a, 0x5a, 0x5a, 0x5a,
    ])
  })
})
