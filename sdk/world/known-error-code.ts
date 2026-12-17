import { WorldErrorCode } from './world.pb.js'

// KNOWN_ERROR_CODE is the highest WorldErrorCode this build decodes. Each
// request that can return a refusal specifies it as its knownErrorCode, so a
// server returns a higher code, which this build would read as success, as
// the call's error instead.
export const KNOWN_ERROR_CODE = WorldErrorCode.ROOT_NOT_HELD

// decodesErrorCode reports whether a client whose request specifies known as
// its knownErrorCode decodes code. Every build decodes the codes through
// OBJECT_NOT_FOUND. A client built before knownErrorCode existed specifies
// UNSPECIFIED.
export function decodesErrorCode(
  known: WorldErrorCode,
  code: WorldErrorCode,
): boolean {
  return code <= WorldErrorCode.OBJECT_NOT_FOUND || code <= known
}
