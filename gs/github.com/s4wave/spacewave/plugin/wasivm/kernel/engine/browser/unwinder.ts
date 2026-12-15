// The unwinder drives a guest's Asyncify exports. It has no GoScript imports,
// so its tests run without the compiled kernel.

// pageSize is the size of a WebAssembly memory page.
export const pageSize = 65536

// unwindPages is the size in pages of the region holding an unwound stack.
export const unwindPages = 4

// unwindHeader is the size of the Asyncify data header at the start of the
// region, which the unwound stack follows.
export const unwindHeader = 8

// unwindRegion is the size in bytes of the region: the header and the stack.
export const unwindRegion = unwindPages * pageSize

// UnwindBoundsError reports an unwound stack that does not lie in the region.
export class UnwindBoundsError extends Error {
  constructor() {
    super('unwound stack outside the unwind region')
    this.name = 'UnwindBoundsError'
  }
}

// AsyncifyExports are the exports Asyncify adds to a guest.
export type AsyncifyExports = {
  asyncify_start_unwind(data: number): void
  asyncify_stop_unwind(): void
  asyncify_start_rewind(data: number): void
  asyncify_stop_rewind(): void
}

// Unwinder drives a guest's Asyncify exports. The unwound stack lives in a
// region of guest memory reserved past the guest's own pages. Between unwind
// and rewind, the stack is held as a copy, so a nested call or another thread
// can reuse the region. The guest writes the stack's end, and memory outside
// the region is the guest's own, so the unwinder takes a stack only from
// inside the region and loads one only when it fits.
export class Unwinder {
  private constructor(
    private readonly asyncify: AsyncifyExports,
    private readonly memory: WebAssembly.Memory,
    // base is the offset of the region.
    readonly base: number,
  ) {}

  // attach reserves the unwind region of an Asyncify guest, or returns null
  // when the guest is not transformed with Asyncify.
  static attach(
    exports: WebAssembly.Exports,
    memory: WebAssembly.Memory,
  ): Unwinder | null {
    const names = [
      'asyncify_start_unwind',
      'asyncify_stop_unwind',
      'asyncify_start_rewind',
      'asyncify_stop_rewind',
    ]
    if (names.some((name) => typeof exports[name] !== 'function')) {
      return null
    }
    const base = memory.grow(unwindPages) * pageSize
    const unwinder = new Unwinder(
      exports as unknown as AsyncifyExports,
      memory,
      base,
    )
    unwinder.setHeader(0)
    return unwinder
  }

  // startUnwind starts unwinding the guest from a host import, into an empty
  // region.
  startUnwind(): void {
    this.setHeader(0)
    this.asyncify.asyncify_start_unwind(this.base)
  }

  // stopUnwind ends the unwind once the export returned and returns a copy
  // of the unwound stack. It throws UnwindBoundsError when the end the guest
  // wrote lies outside the region.
  stopUnwind(): Uint8Array {
    this.asyncify.asyncify_stop_unwind()
    const start = this.base + unwindHeader
    const end = new DataView(this.memory.buffer).getUint32(this.base, true)
    if (end < start || end > this.base + unwindRegion) {
      throw new UnwindBoundsError()
    }
    const stack = new Uint8Array(this.memory.buffer, start, end - start).slice()
    this.setHeader(0)
    return stack
  }

  // startRewind loads an unwound stack and starts rewinding to its import.
  // The caller then calls the same export again. It throws UnwindBoundsError
  // for a stack that does not fit the region.
  startRewind(stack: Uint8Array): void {
    if (stack.length > unwindRegion - unwindHeader) {
      throw new UnwindBoundsError()
    }
    new Uint8Array(
      this.memory.buffer,
      this.base + unwindHeader,
      stack.length,
    ).set(stack)
    this.setHeader(stack.length)
    this.asyncify.asyncify_start_rewind(this.base)
  }

  // stopRewind ends the rewind at the import the guest unwound from.
  stopRewind(): void {
    this.asyncify.asyncify_stop_rewind()
  }

  // setHeader writes the Asyncify data header for a stack of used bytes: the
  // stack's current end and the region's end.
  private setHeader(used: number): void {
    const view = new DataView(this.memory.buffer)
    view.setUint32(this.base, this.base + unwindHeader + used, true)
    view.setUint32(this.base + 4, this.base + unwindRegion, true)
  }
}
