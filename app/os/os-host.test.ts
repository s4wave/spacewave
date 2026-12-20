import { describe, expect, it } from 'vitest'

import {
  DeviceAvailabilityState,
  DeviceCapabilityState,
  DeviceSetupState,
  type Device,
  type DeviceAvailability,
} from '@s4wave/sdk/device/device.pb.js'

import {
  hostRetry,
  hostStatus,
  hostStatusDetail,
  hostStatusLabel,
  osHostDevice,
  type OSHostDevice,
  type OSHostList,
  type OSHostTransport,
} from './os-host.js'

// These cases follow OSHost.tla: a choice stays put when its host is gone
// or unready, and no status ever links a Device that was not chosen.

function device(over: Partial<Device> = {}): Device {
  return {
    peerId: 'peer-lab',
    label: 'Lab Device',
    setupState: DeviceSetupState.DEVICE_SESSION_READY,
    capabilities: [
      {
        id: 'os-host',
        kind: 'os-host',
        state: DeviceCapabilityState.ACTIVE,
        link: { protocolId: 'spacewave/os-services/1/test-space' },
        osHost: {
          spaceId: 'test-space',
          bwrapAvailable: true,
          authoringReady: true,
          sourcesReady: true,
          buildReady: true,
        },
      },
      {
        id: 'forge-worker',
        kind: 'forge-worker',
        label: 'Forge Worker',
        state: DeviceCapabilityState.AVAILABLE,
        link: { objectKey: 'worker/lab', typeId: 'forge/worker' },
      },
    ],
    ...over,
  }
}

function avail(
  d: Device | undefined,
  state = DeviceAvailabilityState.ONLINE,
): DeviceAvailability {
  return { device: d, state }
}

const lab: OSHostDevice = {
  key: 'device/lab',
  label: 'Lab Device',
  peerId: 'peer-lab',
  local: false,
  problem: '',
}
const pi: OSHostDevice = {
  key: 'device/pi',
  label: 'Pi',
  peerId: 'peer-pi',
  local: false,
  problem: 'Pi is offline.',
}
const loaded = (...items: OSHostDevice[]): OSHostList => ({
  state: 'loaded',
  items,
})
const conn = { client: {}, released: false } as unknown as OSHostTransport

describe('osHostDevice', () => {
  it('reads a set up online Device with a Forge Worker as ready', () => {
    expect(osHostDevice('device/lab', avail(device()), 'peer-me')).toEqual(lab)
  })

  it('marks the Device this client runs as local', () => {
    const d = osHostDevice('device/lab', avail(device()), 'peer-lab')
    expect(d.local).toBe(true)
  })

  it('never calls a Device local before the session peer is known', () => {
    const d = osHostDevice('device/lab', avail(device({ peerId: '' })), '')
    expect(d.local).toBe(false)
  })

  it('says why a Device cannot host, in order', () => {
    expect(osHostDevice('device/x', null, '').problem).toBe(
      'device/x could not be read.',
    )
    expect(
      osHostDevice(
        'device/lab',
        avail(device({ setupState: DeviceSetupState.UNKNOWN })),
        '',
      ).problem,
    ).toBe('Lab Device has not finished setting up.')
    expect(
      osHostDevice('device/lab', avail(device({ capabilities: [] })), '')
        .problem,
    ).toBe('Lab Device offers no sandboxed Forge Worker.')
    expect(
      osHostDevice(
        'device/lab',
        avail(device(), DeviceAvailabilityState.OFFLINE),
        '',
      ).problem,
    ).toBe('Lab Device is offline.')
  })

  it('keeps the local Device ready without a live link to itself', () => {
    const d = osHostDevice(
      'device/lab',
      avail(device(), DeviceAvailabilityState.OFFLINE),
      'peer-lab',
    )
    expect(d.problem).toBe('')
  })
})

describe('hostStatus', () => {
  it('waits for the Device list before anything else', () => {
    expect(
      hostStatus({ state: 'reading' }, 'device/lab', { state: 'idle' }),
    ).toEqual({ kind: 'reading' })
    const s = hostStatus({ state: 'failed', message: 'denied' }, '', {
      state: 'idle',
    })
    expect(s).toEqual({ kind: 'unreadable', message: 'denied' })
    expect(hostRetry(s)).toBe(true)
  })

  it('asks for a choice and never picks one itself', () => {
    const s = hostStatus(loaded(lab, pi), '', { state: 'idle' })
    expect(s.kind).toBe('unchosen')
    expect(hostStatusLabel(s)).toBe('Choose a host')
  })

  it('says no host when no Device is ready', () => {
    expect(hostStatus(loaded(pi), '', { state: 'idle' }).kind).toBe('none')
    expect(hostStatus(loaded(), '', { state: 'idle' }).kind).toBe('none')
  })

  it('keeps a removed choice instead of falling back', () => {
    const s = hostStatus(loaded(lab), 'device/gone', {
      state: 'linked',
      connection: conn,
    })
    expect(s).toEqual({ kind: 'removed', key: 'device/gone' })
    expect(hostStatusLabel(s)).toBe('Host removed')
  })

  it('keeps an unready choice and ignores a stale link', () => {
    const s = hostStatus(loaded(lab, pi), 'device/pi', {
      state: 'linked',
      connection: conn,
    })
    expect(s.kind).toBe('unavailable')
    expect(hostStatusLabel(s)).toBe('Host unavailable')
    expect(hostStatusDetail(s)).toBe(
      'Pi is offline. Choose another host or wait for it to return.',
    )
  })

  it('links only the chosen ready host', () => {
    expect(hostStatus(loaded(lab), 'device/lab', { state: 'idle' }).kind).toBe(
      'connecting',
    )
    const s = hostStatus(loaded(lab), 'device/lab', {
      state: 'linked',
      connection: conn,
    })
    expect(s).toEqual({ kind: 'ready', host: lab, connection: conn })
    expect(hostRetry(s)).toBe(false)
  })

  it('words a run host as the host the run stays on', () => {
    const s = hostStatus(loaded(lab, pi), 'device/pi', { state: 'idle' })
    expect(hostStatusDetail(s, 'run')).toBe(
      'Pi is offline. The run stays on it; its progress returns when it does.',
    )
    const ready = hostStatus(loaded(lab), 'device/lab', {
      state: 'linked',
      connection: conn,
    })
    expect(hostStatusDetail(ready, 'run')).toBe('This run is on Lab Device.')
  })

  it('offers Retry when the host refuses', () => {
    const s = hostStatus(loaded(lab), 'device/lab', {
      state: 'refused',
      message: 'access denied',
    })
    expect(hostStatusLabel(s)).toBe('Host refused')
    expect(hostStatusDetail(s)).toBe('Lab Device refused: access denied')
    expect(hostRetry(s)).toBe(true)
  })
})
