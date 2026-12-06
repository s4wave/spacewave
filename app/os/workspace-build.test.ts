import { describe, expect, it } from 'vitest'

import { ForgeJobCreateOp } from '@s4wave/core/forge/job/job.pb.js'
import { buildWorkspaceForgeOp } from './workspace-build.js'

describe('buildWorkspaceForgeOp', () => {
  it('generates a ForgeJobCreateOp matching the workspace board, rehearsal, and approval gate', () => {
    const submission = buildWorkspaceForgeOp(
      {
        name: 'Deck Appliance',
        board: 'valve/steamdeck',
        layers: [
          { name: 'spacewave/os', sourceObjectKey: 'os/skiffos' },
          { name: 'apps/kiosk', sourceObjectKey: 'os/layers/kiosk' },
        ],
        packageTrees: [],
        rehearse: true,
        requireApproval: true,
        sealedAppliance: false,
      },
      'os/configs/deck',
    )

    expect(submission.jobKey).toBe('forge/job/os-build-deck-appliance')
    expect(submission.opId).toBe('spacewave/forge/job/create')
    expect(submission.summary).toContain('valve/steamdeck')
    expect(submission.summary).toContain('spacewave/os + apps/kiosk')

    const decoded = ForgeJobCreateOp.fromBinary(submission.opData)
    expect(decoded.jobKey).toBe('forge/job/os-build-deck-appliance')
    expect(decoded.taskDefs?.map((t) => t.name)).toEqual([
      'build-os-valve/steamdeck',
      'rehearse-qemu',
      'approval-gate',
    ])
  })
})
