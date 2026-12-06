import React, { type DependencyList } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'

import { CreateWizardObjectOp } from '@s4wave/sdk/world/wizard/wizard.pb.js'
import type { WorldQuery } from '@s4wave/sdk/world/world-query.js'
import { keysWorld } from '@s4wave/web/test/world-query.js'

import {
  AddDeviceDefaultName,
  AddDeviceWizardTargetKeyPrefix,
  AddDeviceWizardTypeID,
} from './add-device-wizard.js'

type ApplyWorldOp = (
  opTypeId: string,
  opData: Uint8Array,
  opSender: string,
) => Promise<{ seqno: bigint; sysErr: boolean }>

const h = vi.hoisted<{
  applyWorldOp: ReturnType<typeof vi.fn<ApplyWorldOp>>
  navigateToObjects: ReturnType<typeof vi.fn<(objectKeys: string[]) => void>>
  visibleWizardTypes: Set<string>
  objects: Array<{ objectKey: string; objectType: string }>
  error: Error | null
}>(() => ({
  error: null,
  applyWorldOp: vi
    .fn<ApplyWorldOp>()
    .mockResolvedValue({ seqno: 1n, sysErr: false }),
  navigateToObjects: vi.fn<(objectKeys: string[]) => void>(),
  visibleWizardTypes: new Set<string>(['spacewave/device']),
  objects: [
    { objectKey: 'devices/build-host', objectType: 'spacewave/device' },
    { objectKey: 'hosts/prod', objectType: 'spacewave/ssh-host' },
  ],
}))

vi.mock('@s4wave/web/contexts/SpaceContainerContext.js', () => ({
  SpaceContainerContext: {
    useContext: () => ({
      spaceWorldResource: {},
      spaceWorld: {
        ...keysWorld(() => h.objects.map((obj) => obj.objectKey)),
        applyWorldOp: h.applyWorldOp,
      },
      navigateToObjects: h.navigateToObjects,
    }),
  },
}))

vi.mock('@s4wave/web/hooks/useWorldQuery.js', async () => {
  const { typedObjectsWorld, useFakeWorldQuery } =
    await import('@s4wave/web/test/world-query.js')
  const world = typedObjectsWorld(() => h.objects)
  return {
    useWorldQuery: <T,>(
      _world: unknown,
      query: WorldQuery<T>,
      deps: DependencyList,
    ) => {
      const read = useFakeWorldQuery(world, query, deps)
      if (!h.error) return read
      return {
        value: null,
        loading: false,
        error: h.error,
        last: null,
        retry: () => {},
      }
    },
  }
})

vi.mock('../space/useVisibleObjectWizardTypeSet.js', () => ({
  useVisibleObjectWizardTypeSet: () => h.visibleWizardTypes,
}))

import { ComputersDashboardViewer } from './ComputersDashboardViewer.js'
import { CreateWizardObjectOpTypeID } from '@s4wave/sdk/world/wizard/wizard_typeid.pb.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import { SshHostTypeID } from '@s4wave/sdk/sshhost/sshhost_typeid.pb.js'

describe('ComputersDashboardViewer', () => {
  beforeEach(() => {
    h.visibleWizardTypes = new Set(['spacewave/device'])
    h.objects = [
      { objectKey: 'devices/build-host', objectType: 'spacewave/device' },
      { objectKey: 'hosts/prod', objectType: SshHostTypeID },
    ]
  })

  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
    h.error = null
  })

  function getHeaderAddDeviceButton() {
    const buttons = screen.getAllByRole('button', { name: /add device/i })
    expect(buttons).toHaveLength(1)
    return buttons[0]
  }

  it('consolidates Device and SSH Host objects into one inventory', async () => {
    render(
      <ComputersDashboardViewer
        objectInfo={{}}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    expect(screen.getByText('Computers')).toBeTruthy()
    expect(await screen.findByText('devices/build-host')).toBeTruthy()
    expect(screen.getByText('hosts/prod')).toBeTruthy()
    expect(screen.getAllByText('1')).toHaveLength(2)
  })

  it('shows a failed read alone, with no counts or empty inventory', () => {
    h.error = new Error('world closed')
    render(
      <ComputersDashboardViewer
        objectInfo={{}}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    expect(screen.getByRole('alert').textContent).toContain(
      'Could not read the computers: world closed',
    )
    expect(screen.queryByText('SSH hosts')).toBeNull()
    expect(screen.queryByText('No computers added')).toBeNull()
    expect(screen.queryByRole('button', { name: /add device/i })).toBeNull()
  })

  it('opens the seeded Add Device wizard instead of creating another one', async () => {
    h.objects = [
      {
        objectKey: 'wizard/add-device-seeded',
        objectType: AddDeviceWizardTypeID,
      },
    ]

    render(
      <ComputersDashboardViewer
        objectInfo={{}}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    expect(await screen.findByText('No computers added')).toBeTruthy()
    fireEvent.click(getHeaderAddDeviceButton())

    await waitFor(() =>
      expect(h.navigateToObjects).toHaveBeenCalledWith([
        'wizard/add-device-seeded',
      ]),
    )
    expect(h.applyWorldOp).not.toHaveBeenCalled()
  })

  it('creates the Add Device wizard when no seeded wizard exists', async () => {
    h.objects = []
    render(
      <ComputersDashboardViewer
        objectInfo={{}}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    expect(await screen.findByText('No computers added')).toBeTruthy()
    fireEvent.click(getHeaderAddDeviceButton())

    await waitFor(() =>
      expect(h.applyWorldOp).toHaveBeenCalledWith(
        CreateWizardObjectOpTypeID,
        expect.any(Uint8Array),
        '',
      ),
    )
    const opData: unknown = h.applyWorldOp.mock.calls[0]?.[1]
    if (!(opData instanceof Uint8Array)) {
      throw new Error('expected wizard op bytes')
    }
    const op = CreateWizardObjectOp.fromBinary(opData)
    expect(op.objectKey).toBe('wizard/device-1')
    expect(op.wizardTypeId).toBe(AddDeviceWizardTypeID)
    expect(op.targetTypeId).toBe(DeviceTypeID)
    expect(op.targetKeyPrefix).toBe(AddDeviceWizardTargetKeyPrefix)
    expect(op.name).toBe(AddDeviceDefaultName)
    await waitFor(() =>
      expect(h.navigateToObjects).toHaveBeenCalledWith(['wizard/device-1']),
    )
  })

  it('opens the Device row so DeviceViewer owns terminal capability actions', async () => {
    render(
      <ComputersDashboardViewer
        objectInfo={{}}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    fireEvent.click(
      await screen.findByRole('button', { name: /devices\/build-host/i }),
    )

    expect(h.navigateToObjects).toHaveBeenCalledWith(['devices/build-host'])
  })
})
