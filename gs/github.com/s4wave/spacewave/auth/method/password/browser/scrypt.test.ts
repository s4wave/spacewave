import { scrypt as nobleScrypt } from '@noble/hashes/scrypt.js'
import { describe, expect, it } from 'vitest'

import { scrypt } from './scrypt.js'

const encoder = new TextEncoder()

// hex returns the lowercase hex encoding of bytes.
function hex(bytes: Uint8Array): string {
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}

// nextMessageTask resolves in a task queued behind the tasks already waiting,
// as a message a worker receives during a derivation is.
function nextMessageTask(): Promise<void> {
  return new Promise((resolve) => {
    const channel = new MessageChannel()
    channel.port1.onmessage = () => {
      channel.port1.close()
      resolve()
    }
    channel.port2.postMessage(null)
  })
}

describe('scrypt', () => {
  it('derives the RFC 7914 and golang.org/x/crypto vectors', async () => {
    const vectors = [
      {
        password: '',
        salt: '',
        N: 16,
        r: 1,
        p: 1,
        key: '77d6576238657b203b19ca42c18a0497f16b4844e3074ae8dfdffa3fede21442fcd0069ded0948f8326a753a0fc81f17e8d3e0fb2e0d3628cf35e20c38d18906',
      },
      {
        password: 'password',
        salt: 'NaCl',
        N: 1024,
        r: 8,
        p: 16,
        key: 'fdbabe1c9d3472007856e7190d01e9fe7c6ad7cbc8237830e77376634b3731622eaf30d92e22a3886ff109279d9830dac727afb94a83ee6d8360cbdfa2cc0640',
      },
      {
        password: 'pleaseletmein',
        salt: 'SodiumChloride',
        N: 16384,
        r: 8,
        p: 1,
        key: '7023bdcb3afd7348461c06cd81fd38ebfda8fbba904f8e3ea9b543f6545da1f2d5432955613f0fcf62d49705242a9af9e61e85dc0d651e40dfcf017b45575887',
      },
      {
        password: 'password',
        salt: 'salt',
        N: 2,
        r: 10,
        p: 10,
        key: '482c858e229055e62f41e0ec819a5ee18bdb87251a534f75acd95ac5e50aa15f',
      },
      {
        password: 'p',
        salt: 's',
        N: 2,
        r: 1,
        p: 1,
        key: '48b0d2a8a3272611984c50ebd630af52',
      },
    ]
    for (const { password, salt, N, r, p, key } of vectors) {
      const got = await scrypt(encoder.encode(password), encoder.encode(salt), {
        N,
        r,
        p,
        dkLen: key.length / 2,
      })
      expect(hex(got)).toBe(key)
    }
  })

  it('derives the key of a reference scrypt for the password KDF shape', async () => {
    // The password KDF feeds scrypt a 32-byte key and a 16-byte salt.
    for (const [N, r, p] of [
      [2, 8, 1],
      [256, 8, 1],
      [4096, 8, 4],
      [1024, 3, 2],
      [32768, 8, 1],
    ]) {
      const password = crypto.getRandomValues(new Uint8Array(32))
      const salt = crypto.getRandomValues(new Uint8Array(16))
      const want = nobleScrypt(password, salt, { N, r, p, dkLen: 32 })
      const got = await scrypt(password, salt, { N, r, p, dkLen: 32 })
      expect(hex(got)).toBe(hex(want))
    }
  })

  it('lets queued tasks run while it derives', async () => {
    // Count the message tasks that run before the derivation resolves.
    let done = false
    let tasks = 0
    const pump = (async () => {
      while (!done) {
        await nextMessageTask()
        tasks++
      }
    })()
    await scrypt(new Uint8Array(32), new Uint8Array(16), {
      N: 1 << 15,
      r: 8,
      p: 1,
      dkLen: 32,
      sliceMs: 1,
    })
    done = true
    await pump
    expect(tasks).toBeGreaterThan(4)
  })

  it('rejects with the abort reason at its next yield', async () => {
    // Abort from a task that runs during the derivation.
    const controller = new AbortController()
    const reason = new Error('canceled')
    const derived = scrypt(new Uint8Array(32), new Uint8Array(16), {
      N: 1 << 17,
      r: 8,
      p: 1,
      dkLen: 32,
      signal: controller.signal,
      sliceMs: 1,
    })
    await nextMessageTask()
    controller.abort(reason)
    await expect(derived).rejects.toBe(reason)
  })

  it('rejects an aborted signal before it allocates', async () => {
    const reason = new Error('canceled')
    await expect(
      scrypt(new Uint8Array(32), new Uint8Array(16), {
        N: 2 ** 30,
        r: 8,
        p: 1,
        dkLen: 32,
        signal: AbortSignal.abort(reason),
      }),
    ).rejects.toBe(reason)
  })

  it('rejects the parameters golang.org/x/crypto/scrypt rejects', async () => {
    const invalid: [number, number, number, string][] = [
      [0, 1, 1, 'scrypt: N must be > 1 and a power of 2'],
      [1, 1, 1, 'scrypt: N must be > 1 and a power of 2'],
      [7, 8, 1, 'scrypt: N must be > 1 and a power of 2'],
      [2, 0, 1, 'scrypt: parameters must be > 0'],
      [2, 1, 0, 'scrypt: parameters must be > 0'],
      [2, 2 ** 29, 2, 'scrypt: parameters are too large'],
    ]
    for (const [N, r, p, message] of invalid) {
      await expect(
        scrypt(new Uint8Array(1), new Uint8Array(1), { N, r, p, dkLen: 32 }),
      ).rejects.toThrow(message)
    }
  })
})
