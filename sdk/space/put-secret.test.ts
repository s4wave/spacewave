import { describe, expect, it } from 'vitest'

import { putSecret, type PutSecretOps } from './put-secret.js'

// fakeWorld is an in-memory Space: a map of Secrets by key, the calls made
// against it, and no delete.
function fakeWorld(options?: {
  beforeCreate?: (secrets: Map<string, Uint8Array>) => void
  createError?: Error
  writeError?: Error
  existsError?: Error
}) {
  const secrets = new Map<string, Uint8Array>()
  const calls: string[] = []
  const ops: PutSecretOps = {
    objectExists: async (key) => {
      calls.push('exists')
      if (options?.existsError) throw options.existsError
      return secrets.has(key)
    },
    createSecret: async (req) => {
      calls.push('create')
      options?.beforeCreate?.(secrets)
      if (options?.createError) throw options.createError
      if (secrets.has(req.objectKey ?? ''))
        throw new Error('object already exists')
      secrets.set(req.objectKey ?? '', req.value ?? new Uint8Array())
      return { secret: { nestedSharedObjectId: 'nested' } }
    },
    writeSecretPayload: async (req) => {
      calls.push('write:' + req.expectedKind)
      if (options?.writeError) throw options.writeError
      if (!secrets.has(req.objectKey ?? '')) throw new Error('object not found')
      secrets.set(req.objectKey ?? '', req.value ?? new Uint8Array())
      return {}
    },
  }
  return { secrets, calls, ops }
}

const bytes = (s: string) => new TextEncoder().encode(s)
const text = (b: Uint8Array | undefined) => new TextDecoder().decode(b)

describe('putSecret', () => {
  it('creates a Secret on the first write', async () => {
    const { secrets, calls, ops } = fakeWorld()
    const res = await putSecret(ops, {
      objectKey: 'secrets/k',
      kind: 'api-token',
      value: bytes('one'),
    })
    expect(res.created).toBe(true)
    expect(res.secret?.nestedSharedObjectId).toBe('nested')
    expect(calls).toEqual(['exists', 'create'])
    expect(text(secrets.get('secrets/k'))).toBe('one')
  })

  it('replaces the payload in place on the second write', async () => {
    const { secrets, calls, ops } = fakeWorld()
    const req = { objectKey: 'secrets/k', kind: 'api-token' }
    await putSecret(ops, { ...req, value: bytes('one') })
    calls.length = 0

    const res = await putSecret(ops, {
      ...req,
      value: bytes('two'),
      readerPublicKeyPem: bytes('ignored on replace'),
    })
    expect(res.created).toBe(false)
    expect(res.secret).toBeUndefined()
    // The replacement is one write: no create, and ops has no delete to call.
    expect(calls).toEqual(['exists', 'write:api-token'])
    expect(text(secrets.get('secrets/k'))).toBe('two')
  })

  it('replaces when another caller creates the key first', async () => {
    const { secrets, calls, ops } = fakeWorld({
      beforeCreate: (s) => s.set('secrets/k', bytes('winner')),
    })
    const res = await putSecret(ops, {
      objectKey: 'secrets/k',
      kind: 'api-token',
      value: bytes('loser'),
    })
    expect(res.created).toBe(false)
    expect(calls).toEqual(['exists', 'create', 'exists', 'write:api-token'])
    expect(text(secrets.get('secrets/k'))).toBe('loser')
  })

  it('propagates a create failure when the key is still free', async () => {
    const boom = new Error('provider unavailable')
    const { calls, ops } = fakeWorld({ createError: boom })
    await expect(
      putSecret(ops, { objectKey: 'secrets/k', kind: 'api-token' }),
    ).rejects.toBe(boom)
    expect(calls).toEqual(['exists', 'create', 'exists'])
  })

  it('propagates a replacement failure without creating or deleting', async () => {
    const boom = new Error('expected type secret but got other')
    const { calls, ops } = fakeWorld({ writeError: boom })
    await ops.createSecret({ objectKey: 'secrets/k', kind: 'api-token' })
    calls.length = 0
    await expect(
      putSecret(ops, { objectKey: 'secrets/k', kind: 'api-token' }),
    ).rejects.toBe(boom)
    expect(calls).toEqual(['exists', 'write:api-token'])
  })

  it('propagates a lookup failure without writing', async () => {
    const boom = new Error('world unavailable')
    const { calls, ops } = fakeWorld({ existsError: boom })
    await expect(
      putSecret(ops, { objectKey: 'secrets/k', kind: 'api-token' }),
    ).rejects.toBe(boom)
    expect(calls).toEqual(['exists'])
  })

  it('refuses an empty key before any call', async () => {
    const { calls, ops } = fakeWorld()
    await expect(putSecret(ops, { objectKey: '' })).rejects.toThrow(
      'object_key cannot be empty',
    )
    expect(calls).toEqual([])
  })
})
