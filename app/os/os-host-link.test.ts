import { expect, it } from 'vitest'
import {
  AccessOSServicesRequest,
  AccessOSServicesResponse,
} from '@s4wave/sdk/device/device.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { connectOSHost } from './os-host.js'

// Exercise the default connector through the generated StarPC client. Only
// the wire and World lookup are fixtures, so wrong method bindings fail.
for (const mode of ['ready', 'peer', 'space', 'abort', 'missing service']) {
  it('opens the exact OS host and releases its handles: ' + mode, async () => {
    const abort = new AbortController()
    const closed: number[] = []
    const owned: Disposable[] = []
    const child = { client: {}, released: false, release: () => closed.push(2) }
    const parent = {
      release: () => closed.push(1),
      createRef: (id: number) => {
        expect(id).toBe(2)
        return child
      },
      client: {
        request: async (
          _service: string,
          method: string,
          bytes: Uint8Array,
        ) => {
          expect(method).toBe('AccessOSServices')
          expect(
            AccessOSServicesRequest.fromBinary(bytes).expectedSpaceId,
          ).toBe('test-space')
          if (mode === 'abort') abort.abort()
          return AccessOSServicesResponse.toBinary({
            resourceId: 2,
            spaceId: mode === 'space' ? 'other' : 'test-space',
            peerId: mode === 'peer' ? 'other' : 'linux',
            protocolId: 'spacewave/os-services/1/test-space',
            services:
              mode === 'missing service'
                ? []
                : [
                    'os.workspace.WorkspaceAuthoringService',
                    'os.sources.service.OSSourcesService',
                    'os.build.service.OSBuildService',
                  ],
          })
        },
      },
    }
    const world = {
      accessTypedObject: async (key: string) => {
        expect(key).toBe('devices/thumper')
        return { typeId: 'spacewave/device', resourceId: 1 }
      },
      getResourceRef: () => ({
        createRef: (id: number) => {
          expect(id).toBe(1)
          return parent
        },
      }),
    } as unknown as IWorldState
    const link = connectOSHost(
      world,
      'devices/thumper',
      abort.signal,
      'test-space',
      'linux',
      (resource) => {
        if (resource) owned.push(resource)
        return resource
      },
    )
    if (mode === 'ready') {
      const connected = await link
      expect(connected.client).toBe(child.client)
      expect(closed).toEqual([])
      owned.push(connected)
    } else
      await expect(link).rejects.toThrow(
        mode === 'abort' ? /abort/i : /did not match/,
      )
    for (const resource of owned.reverse()) resource[Symbol.dispose]()
    expect(closed).toEqual([2, 1])
  })
}
