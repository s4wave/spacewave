import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import {
  Config as OSSystemConfig,
  RebootPolicy,
} from '@go/github.com/s4wave/spacewave/os/system/system.pb.js'
import { Revision } from '@go/github.com/s4wave/spacewave/os/system/stager/stager.pb.js'

const mocks = vi.hoisted(() => ({
  values: new Map<string, Uint8Array | null>(),
}))

vi.mock('@s4wave/web/object/object.js', () => ({
  getObjectKey: () => 'machines/garage-pi',
}))

vi.mock('@s4wave/web/contexts/space-container-context.js', () => ({
  SpaceContainerContext: {
    useContext: () => ({ navigateToObjects: vi.fn() }),
  },
}))

vi.mock('@s4wave/web/sync/useObjectQuery.js', () => ({
  useObjectQuery: (_ws: unknown, key: string) => ({
    value: mocks.values.get(key) ?? null,
    loading: false,
    error: null,
    retry: vi.fn(),
  }),
}))

import { MachineOSViewer } from './MachineOSViewer.js'

function seed(policy: RebootPolicy) {
  mocks.values.set(
    'machines/garage-pi',
    OSSystemConfig.toBinary({
      engineId: 'engine',
      objectKey: 'os/release/garage',
      rebootPolicy: policy,
    }),
  )
  mocks.values.set(
    'machines/garage-pi/revision',
    Revision.toBinary({
      update: {
        case: 'readyToReboot',
        value: { hash: { hash: new Uint8Array([0x11, 0x22, 0x33]) } },
      },
    }),
  )
}

// renderViewer passes a connected World whose every method fails the test,
// so the viewer can't send an operation no handler accepts.
function renderViewer() {
  const world = {
    applyWorldOp: vi.fn(() => {
      throw new Error('unexpected World operation')
    }),
    getEngine: vi.fn(() => {
      throw new Error('unexpected engine access')
    }),
  }
  render(
    <MachineOSViewer
      objectInfo={{}}
      worldState={{ value: world, loading: false, error: null } as never}
    />,
  )
  return world
}

// description returns the visible text an element's aria-describedby names.
function description(el: HTMLElement): string {
  const id = el.getAttribute('aria-describedby')
  return (id && document.getElementById(id)?.textContent) || ''
}

describe('MachineOSViewer', () => {
  afterEach(() => {
    cleanup()
    mocks.values.clear()
    vi.clearAllMocks()
  })

  it('disables both Machine actions and shows why', async () => {
    seed(RebootPolicy.MANUAL)
    const user = userEvent.setup()
    const world = renderViewer()

    const select = screen.getByRole('combobox', {
      name: 'Update policy',
    }) as HTMLSelectElement
    expect(select.disabled).toBe(true)
    expect(select.value).toBe(String(RebootPolicy.MANUAL))
    expect(description(select)).toBe(
      "Set reboot_policy on this Machine's System node in its Flowgraph to change it.",
    )
    expect(
      screen.getByText(
        "Set reboot_policy on this Machine's System node in its Flowgraph to change it.",
      ),
    ).toBeTruthy()

    const reboot = screen.getByRole('button', {
      name: /reboot now/i,
    }) as HTMLButtonElement
    expect(reboot.disabled).toBe(true)
    expect(description(reboot)).toBe(
      'Reboot approval runs only on the Machine, and this view cannot reach it.',
    )
    await user.click(reboot)

    expect(screen.getByRole('status').textContent).toContain('Ready to reboot')
    expect(world.applyWorldOp).not.toHaveBeenCalled()
    expect(world.getEngine).not.toHaveBeenCalled()
  })
})
