// Package auth_method_password_browser derives scrypt keys with scrypt.ts
// beside this file, which yields to the event loop between slices of the
// derivation.
import * as $ from '@goscript/builtin/index.js'
import * as context from '@goscript/context/index.js'

import { scrypt } from './scrypt.js'

// Scrypt derives a keyLen byte key from password and salt with the scrypt KDF
// of RFC 7914, byte for byte the key golang.org/x/crypto/scrypt.Key derives
// from the same arguments. A canceled ctx stops the derivation within one
// slice, frees its 128*r*n bytes, and returns ctx's error.
export async function Scrypt(
  ctx: context.Context | null,
  password: $.Bytes,
  salt: $.Bytes,
  n: number,
  r: number,
  p: number,
  keyLen: number,
): Promise<[$.Bytes, $.GoError]> {
  // A canceled context derives nothing.
  const canceled = ctx?.Err() ?? null
  if (canceled) {
    return [null, canceled]
  }

  // Abort the derivation when the context is done, until it settles.
  const abort = new AbortController()
  const stop = ctx ? context.AfterFunc(ctx, () => abort.abort()) : null
  try {
    const key = await scrypt(
      $.bytesToUint8Array(password),
      $.bytesToUint8Array(salt),
      { N: n, r, p, dkLen: keyLen, signal: abort.signal },
    )
    return [key, null]
  } catch (err) {
    const ctxErr = ctx?.Err() ?? null
    if (abort.signal.aborted && ctxErr) {
      return [null, ctxErr]
    }
    return [null, $.newError(err instanceof Error ? err.message : String(err))]
  } finally {
    stop?.()
  }
}
