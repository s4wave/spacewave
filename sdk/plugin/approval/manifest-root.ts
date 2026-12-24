import { ObjectRef } from '../../../db/bucket/bucket.pb.js'
import { Hash } from '../../../net/hash/hash.pb.js'
import { base58Decode, base58Encode } from '../../../net/peer/base58.js'

// manifestRootOf returns the manifest root that a device's approval names: the
// base58 hash of the manifest's root block. It is empty for a ref with no root.
export function manifestRootOf(ref: ObjectRef | undefined): string {
  const hash = ref?.rootRef?.hash
  return hash ? base58Encode(Hash.toBinary(hash)) : ''
}

// parseManifestRoot returns manifestRootOf a base58 manifest ref, or an empty
// string when the ref does not parse.
export function parseManifestRoot(manifestRef: string): string {
  const data = base58Decode(manifestRef)
  if (!data?.length) return ''
  try {
    return manifestRootOf(ObjectRef.fromBinary(data))
  } catch {
    return ''
  }
}
