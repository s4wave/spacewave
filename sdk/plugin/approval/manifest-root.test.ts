import { describe, expect, it } from 'vitest'

import { ObjectRef } from '../../../db/bucket/bucket.pb.js'
import { Hash, HashType } from '../../../net/hash/hash.pb.js'
import { base58Encode } from '../../../net/peer/base58.js'

import { parseManifestRoot } from './manifest-root.js'

describe('parseManifestRoot', () => {
  it('names a build by its root hash alone', () => {
    const hash: Hash = {
      hashType: HashType.HashType_BLAKE3,
      hash: new Uint8Array(32).fill(9),
    }
    const root = base58Encode(Hash.toBinary(hash))
    for (const bucketId of ['one', 'two']) {
      const ref = ObjectRef.toBinary({ rootRef: { hash }, bucketId })
      expect(parseManifestRoot(base58Encode(ref))).toBe(root)
    }
  })

  it('returns nothing for a ref without a root', () => {
    expect(parseManifestRoot('')).toBe('')
    expect(parseManifestRoot('not base58!')).toBe('')
    const bare = ObjectRef.toBinary({ bucketId: 'one' })
    expect(parseManifestRoot(base58Encode(bare))).toBe('')
  })
})
