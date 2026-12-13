import { useReducer } from 'react'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { SandboxViewerBody } from './SandboxViewerBody.js'
import {
  checkSandboxViewerInvariants,
  createInitialSandboxViewerState,
  sandboxViewerReducer,
  type SandboxFixtureMetadata,
  type SandboxViewerActionId,
  type SandboxViewerState,
} from './state.js'

afterEach(() => {
  cleanup()
})

// press finds a bar press or view by its accessible name. Outside a viewer
// pane the bar folds presses by class only, so each stays in the DOM.
function press(name: string): HTMLElement {
  return screen.getByRole('button', { name })
}

const kvmDesktopFixture: SandboxFixtureMetadata = {
  name: 'Spacewave OS Desktop VM',
  backendId: 'kvm-qemu',
  isolationFloor: 'Virtual machine',
  networkMode: 'Space only',
  deviceLabel: 'Studio workstation',
  milliCpu: 6000,
  memoryBytes: 8 * 1024 * 1024 * 1024,
  gpuCards: 1,
  mounts: [
    {
      target: '/work',
      source: 'unixfs/repo-worktree',
      kind: 'unixfs',
      readOnly: false,
    },
  ],
  checkpoints: {
    'sandbox-checkpoint/cp-first': {
      label: 'Fresh install',
      createdAt: new Date('2026-12-09T18:20:00Z'),
      crash: false,
    },
    'sandbox-checkpoint/cp-login': {
      label: 'Logged in',
      createdAt: new Date('2026-12-11T16:05:00Z'),
      crash: false,
    },
  },
  errorMessage: '',
  crashLogText: '[   12.401] Kernel panic - not syncing: VFS root',
  lastFrameLabel: 'Saved when it stopped (1280 × 800)',
  terminalLines: ['$ spacewave status', 'Space connected (NET_SPACE_ONLY)'],
}

const wasiVmFixture: SandboxFixtureMetadata = {
  name: 'Browser WasiVM Sandbox',
  backendId: 'wasm-vm',
  engine: 'wasivm',
  isolationFloor: 'WebAssembly',
  networkMode: 'None (offline)',
  deviceLabel: 'This browser',
  milliCpu: 1000,
  memoryBytes: 512 * 1024 * 1024,
  gpuCards: 0,
  mounts: [
    {
      target: '/src',
      source: 'vm/image/wasivm/default',
      kind: 'unixfs',
      readOnly: true,
    },
  ],
  checkpoints: {},
  errorMessage: '',
  crashLogText: 'wasm trap: unreachable executed in /bin/sh',
  lastFrameLabel: 'Saved when it stopped (640 × 480)',
  terminalLines: ['/bin/sh # ls /src'],
}

function Harness({
  initial,
  metadata,
  onOpenMount,
}: {
  initial?: Partial<SandboxViewerState>
  metadata: SandboxFixtureMetadata
  onOpenMount?: (source: string) => void
}) {
  const [state, dispatch] = useReducer(
    sandboxViewerReducer,
    initial,
    createInitialSandboxViewerState,
  )
  const onAction = (action: SandboxViewerActionId, checkpointKey?: string) => {
    switch (action) {
      case 'boot':
        dispatch({ type: 'click_boot' })
        break
      case 'restore':
        dispatch({
          type: 'click_restore',
          checkpointKey: checkpointKey ?? state.activeCheckpointKey,
        })
        break
      case 'cancel':
        dispatch({ type: 'click_cancel' })
        break
      case 'stop':
        dispatch({ type: 'click_stop' })
        break
      case 'take_control':
        dispatch({ type: 'click_take_control' })
        break
      case 'release_control':
        dispatch({ type: 'click_release_control' })
        break
      case 'snapshot':
        dispatch({ type: 'click_snapshot' })
        break
      case 'cold_boot_disk':
        dispatch({ type: 'click_cold_boot_disk' })
        break
    }
  }
  return (
    <SandboxViewerBody
      state={state}
      metadata={metadata}
      onAction={onAction}
      onOpenMount={onOpenMount}
      onSelectTab={(tab) => dispatch({ type: 'select_tab', tab })}
      onDismissChangedElsewhere={() =>
        dispatch({ type: 'dismiss_changed_elsewhere' })
      }
    />
  )
}

describe('SandboxViewerBody', () => {
  it('renders KVM desktop VM dormant card, running takeover + Esc release, tabs, and crash artifacts', () => {
    render(
      <Harness
        initial={{
          phase: 'dormant',
          hasCheckpoint: true,
          activeCheckpointKey: 'sandbox-checkpoint/cp-login',
          checkpointKeys: ['sandbox-checkpoint/cp-login'],
          backendId: 'kvm-qemu',
          deviceKey: 'devices/thumper',
        }}
        metadata={kvmDesktopFixture}
      />,
    )

    // Dormant with checkpoint shows Boot and Restore.
    expect(screen.getByTestId('sandbox-dormant-card')).toBeTruthy()
    expect(press('Boot')).toBeTruthy()
    expect(press('Restore')).toBeTruthy()

    // Click Boot -> booting -> Stop shown, Boot absent.
    fireEvent.click(press('Boot'))
    expect(screen.getByTestId('sandbox-progress-view')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Boot' })).toBeNull()
    expect(press('Stop')).toBeTruthy()

    // Running watch -> Take Control -> running_control -> Escape releases control.
    cleanup()
    const { rerender } = render(
      <Harness
        initial={{
          phase: 'running_watch',
          hasCheckpoint: true,
          checkpointKeys: ['sandbox-checkpoint/cp-login'],
          activeCheckpointKey: 'sandbox-checkpoint/cp-login',
          backendId: 'kvm-qemu',
          deviceKey: 'devices/thumper',
        }}
        metadata={kvmDesktopFixture}
      />,
    )
    fireEvent.click(press('Take control'))
    expect(screen.getByTestId('sandbox-control-banner')).toBeTruthy()
    expect(press('Release control')).toBeTruthy()

    fireEvent.keyDown(window, { key: 'Escape' })
    expect(screen.queryByTestId('sandbox-control-banner')).toBeNull()
    expect(press('Take control')).toBeTruthy()

    // Switch through Terminal, Files, and Checkpoints tabs.
    fireEvent.click(press('Terminal'))
    expect(screen.getByTestId('sandbox-terminal-panel')).toBeTruthy()
    fireEvent.click(press('Files'))
    expect(screen.getByTestId('sandbox-files-panel')).toBeTruthy()
    fireEvent.click(press('Checkpoints'))
    expect(screen.getByTestId('sandbox-checkpoints-panel')).toBeTruthy()

    // ABI mismatch prompt shows Disk-only cold boot and Cancel.
    rerender(
      <SandboxViewerBody
        state={createInitialSandboxViewerState({
          phase: 'abi_mismatch',
          hasCheckpoint: true,
          activeCheckpointKey: 'sandbox-checkpoint/cp-login',
          backendId: 'kvm-qemu',
          deviceKey: 'devices/thumper',
        })}
        metadata={kvmDesktopFixture}
        onAction={() => {}}
        onSelectTab={() => {}}
        onDismissChangedElsewhere={() => {}}
      />,
    )
    expect(screen.getByTestId('sandbox-abi-mismatch-view')).toBeTruthy()
    expect(press('Boot from disk')).toBeTruthy()
    expect(press('Cancel')).toBeTruthy()

    // Failed crash view retains last display frame and serial logs.
    const failedState = createInitialSandboxViewerState({
      phase: 'failed',
      hasCheckpoint: true,
      hasCrashArtifacts: true,
      errorMessage: 'kernel panic',
      backendId: 'kvm-qemu',
      deviceKey: 'devices/thumper',
    })
    expect(checkSandboxViewerInvariants(failedState)).toEqual([])
    rerender(
      <SandboxViewerBody
        state={failedState}
        metadata={kvmDesktopFixture}
        onAction={() => {}}
        onSelectTab={() => {}}
        onDismissChangedElsewhere={() => {}}
      />,
    )
    expect(screen.getByTestId('sandbox-crash-view')).toBeTruthy()
    expect(screen.getByTestId('sandbox-crash-last-frame')).toBeTruthy()
    expect(screen.getByTestId('sandbox-crash-logs')).toBeTruthy()
  })

  it('renders browser WasiVM fixture and handles changedElsewhere and deleted states', () => {
    const { rerender } = render(
      <SandboxViewerBody
        state={createInitialSandboxViewerState({
          phase: 'running_watch',
          changedElsewhere: true,
          backendId: 'wasm-vm',
          deviceKey: 'devices/browser',
        })}
        metadata={wasiVmFixture}
        onAction={() => {}}
        onSelectTab={() => {}}
        onDismissChangedElsewhere={() => {}}
      />,
    )
    expect(screen.getByTestId('sandbox-changed-elsewhere')).toBeTruthy()
    expect(screen.getByTestId('sandbox-screen-stage')).toBeTruthy()

    rerender(
      <SandboxViewerBody
        state={createInitialSandboxViewerState({
          phase: 'dormant',
          deleted: true,
        })}
        metadata={wasiVmFixture}
        onAction={() => {}}
        onSelectTab={() => {}}
        onDismissChangedElsewhere={() => {}}
      />,
    )
    expect(
      screen.getByText(/This sandbox was deleted\. Close this tab/),
    ).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Boot' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Close' })).toBeNull()

    // With a close handler the deleted notice offers Close.
    let closed = 0
    rerender(
      <SandboxViewerBody
        state={createInitialSandboxViewerState({ deleted: true })}
        metadata={wasiVmFixture}
        onAction={() => {}}
        onSelectTab={() => {}}
        onDismissChangedElsewhere={() => {}}
        onClose={() => closed++}
      />,
    )
    expect(screen.getByText('This sandbox was deleted.')).toBeTruthy()
    fireEvent.click(press('Close'))
    expect(closed).toBe(1)
  })

  it('names the failed press and offers Retry and Dismiss', () => {
    let retried = 0
    let dismissed = 0
    render(
      <SandboxViewerBody
        state={createInitialSandboxViewerState({ phase: 'running_watch' })}
        metadata={kvmDesktopFixture}
        actionError={{ action: 'snapshot', message: 'no free disk space' }}
        onAction={() => {}}
        onSelectTab={() => {}}
        onDismissChangedElsewhere={() => {}}
        onRetryAction={() => retried++}
        onDismissActionError={() => dismissed++}
      />,
    )
    expect(screen.getByTestId('sandbox-action-error').textContent).toContain(
      'Could not save a checkpoint: no free disk space',
    )
    fireEvent.click(press('Retry'))
    fireEvent.click(press('Dismiss'))
    expect([retried, dismissed]).toEqual([1, 1])
  })

  it('speaks plainly about the backend, mounts and another Device', () => {
    render(
      <SandboxViewerBody
        state={createInitialSandboxViewerState({
          phase: 'dormant',
          changedElsewhere: true,
          backendId: 'kvm-qemu',
        })}
        metadata={kvmDesktopFixture}
        onAction={() => {}}
        onSelectTab={() => {}}
        onDismissChangedElsewhere={() => {}}
      />,
    )
    const root = screen.getByTestId('sandbox-viewer-root')
    expect(root.textContent).toContain('Virtual machine')
    expect(root.textContent).not.toContain('kvm-qemu')
    expect(root.textContent).not.toContain('(unixfs)')
    expect(root.textContent).toContain('unixfs/repo-worktree · Space folder')
    expect(
      screen.getByTestId('sandbox-changed-elsewhere').textContent,
    ).toContain('Another Device changed this sandbox')
    expect(screen.getByTestId('sandbox-dormant-notice')).toBeTruthy()
  })

  it('names checkpoints, restores the row pressed, and opens a mount', () => {
    const keys = ['sandbox-checkpoint/cp-first', 'sandbox-checkpoint/cp-login']
    const opened: string[] = []
    render(
      <Harness
        initial={{
          phase: 'running_watch',
          activeTab: 'checkpoints',
          checkpointKeys: keys,
          deviceKey: 'devices/thumper',
        }}
        metadata={kvmDesktopFixture}
        onOpenMount={(source) => opened.push(source)}
      />,
    )
    const panel = screen.getByTestId('sandbox-checkpoints-panel')
    expect(screen.getByTestId('sandbox-restore-note').textContent).toContain(
      'replaces the running sandbox',
    )
    // The Current row, the last key, offers no Restore of itself.
    expect(
      [...panel.querySelectorAll('button')].filter(
        (b) => b.textContent === 'Restore',
      ),
    ).toHaveLength(1)
    expect(panel.textContent).toContain('Fresh install')
    expect(panel.textContent).toContain('Logged in')
    expect(panel.textContent).not.toContain('sandbox-checkpoint/')

    // Restore on the older row boots from it.
    const rows = panel.querySelectorAll('button')
    const older = [...rows].find((b) => b.textContent === 'Restore')
    expect(older).toBeTruthy()
    fireEvent.click(older!)
    expect(screen.getByTestId('sandbox-progress-view').textContent).toContain(
      'Booting on Studio workstation',
    )

    cleanup()
    render(
      <Harness
        initial={{ phase: 'running_watch', activeTab: 'files' }}
        metadata={kvmDesktopFixture}
        onOpenMount={(source) => opened.push(source)}
      />,
    )
    fireEvent.click(press('Open'))
    expect(opened).toEqual(['unixfs/repo-worktree'])
  })

  it('opens a sandbox without a display on Terminal with no Take control', () => {
    render(
      <Harness
        initial={{ phase: 'running_watch', hasDisplay: false }}
        metadata={wasiVmFixture}
      />,
    )
    expect(screen.getByTestId('sandbox-terminal-panel')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Take control' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Screen' })).toBeNull()
    expect(screen.getByTestId('sandbox-no-display').textContent).toContain(
      'This sandbox has no screen',
    )
    expect(
      screen.getByTestId('sandbox-terminal-input-cue').textContent,
    ).toContain('output only')
  })
})
