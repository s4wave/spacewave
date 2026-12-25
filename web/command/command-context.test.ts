import { describe, expect, it } from 'vitest'
import { WatchCommandsResponse } from '@s4wave/sdk/command/registry/registry.pb.js'

import { readCommandStates } from './command-context.js'

describe('readCommandStates', () => {
  it('keeps a disabled command disabled after it crosses the wire', () => {
    const sent = WatchCommandsResponse.toBinary({
      commands: [
        { resourceId: 1, active: true, enabled: false },
        { resourceId: 2, active: true, enabled: true },
      ],
    })

    const states = readCommandStates(
      WatchCommandsResponse.fromBinary(sent).commands,
    )

    expect(states.map((state) => state.enabled)).toEqual([false, true])
  })
})
