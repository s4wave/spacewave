import { describe, expect, it } from 'vitest'

import {
  DeviceAvailabilityState,
  DeviceCapabilityState,
  type Device,
} from '@s4wave/sdk/device/device.pb.js'

import {
  DeviceCapabilityKindSshClient,
  isSelectableSshDelegate,
  NO_SSH_ROUTE_REASON,
  resolveSshRoute,
  type SshDelegateCandidate,
} from './ssh-route.js'

const onlineDelegate: SshDelegateCandidate = {
  deviceObjectKey: 'devices/forge',
  devicePeerId: 'peer-forge',
  deviceLabel: 'Forge Box',
}

describe('ssh-route', () => {
  it('selects direct SSH on desktop when no delegate is preferred', () => {
    expect(resolveSshRoute(true, [onlineDelegate])).toEqual({ kind: 'direct' })
  })

  it('selects an explicit delegate even on desktop when preferred', () => {
    expect(resolveSshRoute(true, [onlineDelegate], 'devices/forge')).toEqual({
      kind: 'delegated',
      ...onlineDelegate,
    })
  })

  it('selects the first online delegate in the browser', () => {
    expect(resolveSshRoute(false, [onlineDelegate])).toEqual({
      kind: 'delegated',
      ...onlineDelegate,
    })
  })

  it('returns none in the browser when no online delegate exists', () => {
    expect(resolveSshRoute(false, [])).toEqual({
      kind: 'none',
      reason: NO_SSH_ROUTE_REASON,
    })
  })

  it('only accepts online Devices with an available or active ssh-client capability', () => {
    const device: Device = {
      peerId: 'peer-forge',
      label: 'Forge Box',
      capabilities: [
        {
          id: 'ssh-client',
          kind: DeviceCapabilityKindSshClient,
          label: 'SSH Client',
          state: DeviceCapabilityState.AVAILABLE,
        },
      ],
    }
    expect(
      isSelectableSshDelegate({
        device,
        state: DeviceAvailabilityState.ONLINE,
      }),
    ).toBe(true)
    expect(
      isSelectableSshDelegate({
        device,
        state: DeviceAvailabilityState.OFFLINE,
      }),
    ).toBe(false)
    expect(
      isSelectableSshDelegate({
        device: {
          ...device,
          capabilities: [
            {
              id: 'ssh-client',
              kind: DeviceCapabilityKindSshClient,
              label: 'SSH Client',
              state: DeviceCapabilityState.DISABLED,
            },
          ],
        },
        state: DeviceAvailabilityState.ONLINE,
      }),
    ).toBe(false)
  })
})
