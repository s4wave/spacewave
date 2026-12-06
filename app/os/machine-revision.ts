import {
  Config as OSSystemConfig,
  RebootPolicy,
  type Config as OSSystemConfigMsg,
} from '@go/github.com/s4wave/spacewave/os/system/system.pb.js'
import {
  Revision,
  type Revision as RevisionMsg,
} from '@go/github.com/s4wave/spacewave/os/system/stager/stager.pb.js'

/** revisionKeyForSystem derives the companion stager.Revision key for an os/system object. */
export function revisionKeyForSystem(systemKey: string): string {
  return systemKey ? `${systemKey}/revision` : ''
}

/** decodeOSSystemConfig decodes a serialized os.system.Config message if present. */
export function decodeOSSystemConfig(
  bytes: Uint8Array | null | undefined,
  fallbackKey: string,
): OSSystemConfigMsg {
  if (bytes && bytes.length > 0) {
    try {
      return OSSystemConfig.fromBinary(bytes)
    } catch {
      // Fall through to default config.
    }
  }
  return {
    objectKey: fallbackKey,
    rebootPolicy: RebootPolicy.AUTO_LATEST,
  }
}

/** decodeStagerRevision decodes a serialized os.system.stager.Revision message if present. */
export function decodeStagerRevision(
  bytes: Uint8Array | null | undefined,
): RevisionMsg {
  if (bytes && bytes.length > 0) {
    try {
      return Revision.fromBinary(bytes)
    } catch {
      // Fall through to empty revision.
    }
  }
  return {}
}
