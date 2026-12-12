import { pbkdf2 } from '@noble/hashes/pbkdf2.js'
import { sha256 } from '@noble/hashes/sha2.js'

// ScryptOptions are the scrypt cost parameters and how the derivation shares
// its thread.
export interface ScryptOptions {
  // N is the CPU and memory cost, a power of two above 1.
  N: number
  // r is the block size parameter.
  r: number
  // p is the parallelization parameter.
  p: number
  // dkLen is the length of the derived key in bytes.
  dkLen: number
  // signal aborts the derivation. The promise rejects with the signal's
  // reason at the next yield, at most one slice later.
  signal?: AbortSignal
  // sliceMs is how long the derivation computes before it yields to the event
  // loop. It defaults to defaultSliceMs.
  sliceMs?: number
}

// defaultSliceMs is the default computing time between two yields. A task that
// waits behind the derivation, such as an RPC message, waits at most this
// long.
export const defaultSliceMs = 8

// maxSafeInt is the largest size the parameter checks accept.
const maxSafeInt = Number.MAX_SAFE_INTEGER

// littleEndian reports whether typed arrays store words least significant byte
// first, the order scrypt reads its blocks in.
const littleEndian = new Uint8Array(new Uint32Array([1]).buffer)[0] === 1

// Yielder returns control to the event loop and resumes in a later task.
interface Yielder {
  // next resolves in a new task, after the tasks already queued.
  next(): Promise<void>
  // close releases the yielder.
  close(): void
}

// newYielder returns a yielder that resumes through a MessageChannel message
// in a browser, through setImmediate in Node and Bun, and through a timer
// where there is neither.
//
// The resumption must be an ordinary task. scheduler.yield() resumes ahead of
// the message tasks queued on a worker, so a derivation that yields with it
// keeps the worker from answering any message until it finishes. A zero
// timeout is an ordinary task, but a browser makes nested timers wait 4ms
// each. Node and Bun deliver the messages a port posts to itself before they
// run timers or other ports, which setImmediate does not.
function newYielder(): Yielder {
  const immediate = (globalThis as { setImmediate?: (fn: () => void) => void })
    .setImmediate
  if (typeof immediate === 'function') {
    return {
      next: () => new Promise((resolve) => immediate(resolve)),
      close: () => {},
    }
  }
  if (typeof MessageChannel === 'undefined') {
    return {
      next: () => new Promise((resolve) => setTimeout(resolve, 0)),
      close: () => {},
    }
  }
  const channel = new MessageChannel()
  let resume: (() => void) | null = null
  channel.port1.onmessage = () => {
    const fn = resume
    resume = null
    fn?.()
  }
  return {
    next: () =>
      new Promise((resolve) => {
        resume = resolve
        channel.port2.postMessage(null)
      }),
    close: () => {
      channel.port1.onmessage = null
      channel.port1.close()
      channel.port2.close()
    },
  }
}

// checkScryptOptions throws on parameters scrypt does not accept. The checks
// and their messages are those of golang.org/x/crypto/scrypt.
function checkScryptOptions(N: number, r: number, p: number, dkLen: number) {
  for (const value of [N, r, p, dkLen]) {
    if (!Number.isSafeInteger(value)) {
      throw new Error('scrypt: parameters must be integers')
    }
  }
  if (N <= 1 || N > 2 ** 32 || !Number.isInteger(Math.log2(N))) {
    throw new Error('scrypt: N must be > 1 and a power of 2')
  }
  if (r <= 0 || p <= 0 || dkLen <= 0) {
    throw new Error('scrypt: parameters must be > 0')
  }
  if (
    r * p >= 2 ** 30 ||
    r > maxSafeInt / 128 / p ||
    r > maxSafeInt / 256 ||
    N > maxSafeInt / 128 / r
  ) {
    throw new Error('scrypt: parameters are too large')
  }
}

// rotl rotates the 32-bit word a left by b bits.
function rotl(a: number, b: number): number {
  return (a << b) | (a >>> (32 - b))
}

// xorSalsa8 writes Salsa20/8(prev XOR input) to out. Each argument pair is an
// array and the offset of a 16-word block in it. out may be the input block.
function xorSalsa8(
  prev: Uint32Array,
  pi: number,
  input: Uint32Array,
  ii: number,
  out: Uint32Array,
  oi: number,
) {
  // Load prev XOR input.
  const y00 = prev[pi++] ^ input[ii++]
  const y01 = prev[pi++] ^ input[ii++]
  const y02 = prev[pi++] ^ input[ii++]
  const y03 = prev[pi++] ^ input[ii++]
  const y04 = prev[pi++] ^ input[ii++]
  const y05 = prev[pi++] ^ input[ii++]
  const y06 = prev[pi++] ^ input[ii++]
  const y07 = prev[pi++] ^ input[ii++]
  const y08 = prev[pi++] ^ input[ii++]
  const y09 = prev[pi++] ^ input[ii++]
  const y10 = prev[pi++] ^ input[ii++]
  const y11 = prev[pi++] ^ input[ii++]
  const y12 = prev[pi++] ^ input[ii++]
  const y13 = prev[pi++] ^ input[ii++]
  const y14 = prev[pi++] ^ input[ii++]
  const y15 = prev[pi++] ^ input[ii++]
  let x00 = y00
  let x01 = y01
  let x02 = y02
  let x03 = y03
  let x04 = y04
  let x05 = y05
  let x06 = y06
  let x07 = y07
  let x08 = y08
  let x09 = y09
  let x10 = y10
  let x11 = y11
  let x12 = y12
  let x13 = y13
  let x14 = y14
  let x15 = y15

  // Run the eight rounds as four column and row round pairs.
  for (let i = 0; i < 8; i += 2) {
    x04 ^= rotl((x00 + x12) | 0, 7)
    x08 ^= rotl((x04 + x00) | 0, 9)
    x12 ^= rotl((x08 + x04) | 0, 13)
    x00 ^= rotl((x12 + x08) | 0, 18)
    x09 ^= rotl((x05 + x01) | 0, 7)
    x13 ^= rotl((x09 + x05) | 0, 9)
    x01 ^= rotl((x13 + x09) | 0, 13)
    x05 ^= rotl((x01 + x13) | 0, 18)
    x14 ^= rotl((x10 + x06) | 0, 7)
    x02 ^= rotl((x14 + x10) | 0, 9)
    x06 ^= rotl((x02 + x14) | 0, 13)
    x10 ^= rotl((x06 + x02) | 0, 18)
    x03 ^= rotl((x15 + x11) | 0, 7)
    x07 ^= rotl((x03 + x15) | 0, 9)
    x11 ^= rotl((x07 + x03) | 0, 13)
    x15 ^= rotl((x11 + x07) | 0, 18)
    x01 ^= rotl((x00 + x03) | 0, 7)
    x02 ^= rotl((x01 + x00) | 0, 9)
    x03 ^= rotl((x02 + x01) | 0, 13)
    x00 ^= rotl((x03 + x02) | 0, 18)
    x06 ^= rotl((x05 + x04) | 0, 7)
    x07 ^= rotl((x06 + x05) | 0, 9)
    x04 ^= rotl((x07 + x06) | 0, 13)
    x05 ^= rotl((x04 + x07) | 0, 18)
    x11 ^= rotl((x10 + x09) | 0, 7)
    x08 ^= rotl((x11 + x10) | 0, 9)
    x09 ^= rotl((x08 + x11) | 0, 13)
    x10 ^= rotl((x09 + x08) | 0, 18)
    x12 ^= rotl((x15 + x14) | 0, 7)
    x13 ^= rotl((x12 + x15) | 0, 9)
    x14 ^= rotl((x13 + x12) | 0, 13)
    x15 ^= rotl((x14 + x13) | 0, 18)
  }

  // Add the round input to the round output.
  out[oi++] = (y00 + x00) | 0
  out[oi++] = (y01 + x01) | 0
  out[oi++] = (y02 + x02) | 0
  out[oi++] = (y03 + x03) | 0
  out[oi++] = (y04 + x04) | 0
  out[oi++] = (y05 + x05) | 0
  out[oi++] = (y06 + x06) | 0
  out[oi++] = (y07 + x07) | 0
  out[oi++] = (y08 + x08) | 0
  out[oi++] = (y09 + x09) | 0
  out[oi++] = (y10 + x10) | 0
  out[oi++] = (y11 + x11) | 0
  out[oi++] = (y12 + x12) | 0
  out[oi++] = (y13 + x13) | 0
  out[oi++] = (y14 + x14) | 0
  out[oi++] = (y15 + x15) | 0
}

// blockMix writes scryptBlockMix of the 2r 16-word blocks of input at ii to
// out at oi. The two ranges must not overlap. Even output blocks fill the
// first half of the output and odd blocks the second.
function blockMix(
  input: Uint32Array,
  ii: number,
  out: Uint32Array,
  oi: number,
  r: number,
) {
  let head = oi
  let tail = oi + 16 * r
  let prev = input
  let pi = ii + (2 * r - 1) * 16
  for (let i = 0; i < r; i++, head += 16, tail += 16, ii += 32) {
    xorSalsa8(prev, pi, input, ii, out, head)
    xorSalsa8(out, head, input, ii + 16, out, tail)
    prev = out
    pi = tail
  }
}

// fillTable writes table entries from to end-1 of the block table v, each the
// blockMix of the entry before it.
function fillTable(
  v: Uint32Array,
  blockWords: number,
  r: number,
  from: number,
  end: number,
) {
  for (let i = from; i < end; i++) {
    blockMix(v, (i - 1) * blockWords, v, i * blockWords, r)
  }
}

// mixBlock replaces the block of b at bi count times with the blockMix of the
// block XOR the table entry that the block's last 16 words select.
function mixBlock(
  b: Uint32Array,
  bi: number,
  v: Uint32Array,
  tmp: Uint32Array,
  r: number,
  mask: number,
  count: number,
) {
  const blockWords = tmp.length
  const selector = bi + blockWords - 16
  for (let i = 0; i < count; i++) {
    const j = ((b[selector] & mask) >>> 0) * blockWords
    for (let k = 0; k < blockWords; k++) {
      tmp[k] = b[bi + k] ^ v[j + k]
    }
    blockMix(tmp, 0, b, bi, r)
  }
}

// scrypt derives a dkLen byte key from password and salt with the scrypt KDF
// of RFC 7914, byte for byte the key golang.org/x/crypto/scrypt derives.
//
// The derivation computes for at most sliceMs at a time and then yields to
// the event loop as an ordinary task, so the thread it runs on, such as a
// plugin worker, keeps serving its other tasks. It holds 128*r*N bytes until
// it resolves or rejects, and clears them before either.
export async function scrypt(
  password: Uint8Array,
  salt: Uint8Array,
  opts: ScryptOptions,
): Promise<Uint8Array> {
  // Check the parameters and the abort signal before allocating.
  const { N, r, p, dkLen, signal } = opts
  const sliceMs = opts.sliceMs ?? defaultSliceMs
  checkScryptOptions(N, r, p, dkLen)
  if (!littleEndian) {
    throw new Error('scrypt: big-endian hosts are not supported')
  }
  signal?.throwIfAborted()

  // Expand the password into p blocks, then allocate the N block table.
  const blockWords = 32 * r
  const expanded = pbkdf2(sha256, password, salt, { c: 1, dkLen: 128 * r * p })
  const b = new Uint32Array(blockWords * p)
  const bBytes = new Uint8Array(b.buffer)
  bBytes.set(expanded)
  expanded.fill(0)
  let v: Uint32Array
  try {
    v = new Uint32Array(blockWords * N)
  } catch {
    bBytes.fill(0)
    throw new Error('scrypt: not enough memory for the block table')
  }
  const tmp = new Uint32Array(blockWords)

  // pause yields to the event loop once the slice is spent, then honors the
  // abort signal. It checks the clock once per batch of block mixes.
  const yielder = newYielder()
  const batch = Math.max(1, Math.floor(2048 / r))
  let sliceStart = performance.now()
  const pause = async () => {
    const spent = performance.now() - sliceStart
    if (spent >= 0 && spent < sliceMs) return
    await yielder.next()
    signal?.throwIfAborted()
    sliceStart = performance.now()
  }

  try {
    // Mix each of the p blocks through the table.
    for (let bi = 0; bi < b.length; bi += blockWords) {
      // Fill the table: V[0] is the block and V[i] is BlockMix(V[i-1]).
      v.set(b.subarray(bi, bi + blockWords))
      for (let i = 1; i < N; i += batch) {
        fillTable(v, blockWords, r, i, Math.min(N, i + batch))
        await pause()
      }
      blockMix(v, (N - 1) * blockWords, b, bi, r)

      // Mix the block with the table entry its last 64 bytes select, N times.
      for (let i = 0; i < N; i += batch) {
        mixBlock(b, bi, v, tmp, r, N - 1, Math.min(batch, N - i))
        await pause()
      }
    }

    // Compress the mixed blocks into the key.
    return pbkdf2(sha256, password, bBytes, { c: 1, dkLen })
  } finally {
    // Clear everything derived from the password.
    yielder.close()
    v.fill(0)
    b.fill(0)
    tmp.fill(0)
  }
}
