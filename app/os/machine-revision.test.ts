import { describe, expect, it } from 'vitest'

import {
  Config as OSSystemConfig,
  RebootPolicy,
} from '@go/github.com/s4wave/spacewave/os/system/system.pb.js'
import { Revision } from '@go/github.com/s4wave/spacewave/os/system/stager/stager.pb.js'
import {
  decodeOSSystemConfig,
  decodeStagerRevision,
  revisionKeyForSystem,
} from './machine-revision.js'

describe('machine-revision helpers', () => {
  it('derives companion stager revision key and decodes config and revision binaries', () => {
    expect(revisionKeyForSystem('machines/deck/os')).toBe(
      'machines/deck/os/revision',
    )

    const cfgBytes = OSSystemConfig.toBinary({
      objectKey: 'os/releases/v2',
      rebootPolicy: RebootPolicy.MANUAL,
    })
    const cfg = decodeOSSystemConfig(cfgBytes, 'fallback')
    expect(cfg.objectKey).toBe('os/releases/v2')
    expect(cfg.rebootPolicy).toBe(RebootPolicy.MANUAL)

    const revBytes = Revision.toBinary({
      accepted: { hash: { hash: new Uint8Array([1, 2, 3]) } },
      update: {
        case: 'readyToReboot',
        value: { hash: { hash: new Uint8Array([4, 5, 6]) } },
      },
    })
    const rev = decodeStagerRevision(revBytes)
    expect(rev.update?.case).toBe('readyToReboot')
  })
})
