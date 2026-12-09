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

const kvmDesktopFixture: SandboxFixtureMetadata = {
  name: 'Spacewave OS Desktop VM',
  backendId: 'kvm-qemu',
  isolationFloor: 'Hardware KVM VM',
  networkMode: 'Space only',
  deviceName: 'thumper',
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
  checkpointKeys: ['sandbox-checkpoint/cp-login'],
  activeCheckpointKey: 'sandbox-checkpoint/cp-login',
  errorMessage: '',
  crashLogText: '[   12.401] Kernel panic - not syncing: VFS root',
  lastFrameLabel: 'Last Wayland desktop frame (1280x800)',
  terminalLines: ['$ spacewave status', 'Space connected (NET_SPACE_ONLY)'],
}

const wasiVmFixture: SandboxFixtureMetadata = {
  name: 'Browser WasiVM Sandbox',
  backendId: 'wasm-vm',
  engine: 'wasivm',
  isolationFloor: 'WebAssembly VM',
  networkMode: 'None (offline)',
  deviceName: 'browser-local',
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
  checkpointKeys: [],
  activeCheckpointKey: '',
  errorMessage: '',
  crashLogText: 'wasm trap: unreachable executed in /bin/sh',
  lastFrameLabel: 'Last WasiVM compositor frame (640x480)',
  terminalLines: ['/bin/sh # ls /src'],
}

function Harness({
  initial,
  metadata,
}: {
  initial?: Partial<SandboxViewerState>
  metadata: SandboxFixtureMetadata
}) {
  const [state, dispatch] = useReducer(
    sandboxViewerReducer,
    initial,
    createInitialSandboxViewerState,
  )
  const onAction = (action: SandboxViewerActionId) => {
    switch (action) {
      case 'boot':
        dispatch({ type: 'click_boot' })
        break
      case 'restore':
        dispatch({ type: 'click_restore' })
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
          deviceName: 'thumper',
        }}
        metadata={kvmDesktopFixture}
      />,
    )

    // Dormant with checkpoint shows Boot and Restore.
    expect(screen.getByTestId('sandbox-dormant-card')).toBeTruthy()
    expect(screen.getByTestId('sandbox-action-boot')).toBeTruthy()
    expect(screen.getByTestId('sandbox-action-restore')).toBeTruthy()

    // Click Boot -> booting -> Stop shown, Boot absent.
    fireEvent.click(screen.getByTestId('sandbox-action-boot'))
    expect(screen.getByTestId('sandbox-progress-view')).toBeTruthy()
    expect(screen.queryByTestId('sandbox-action-boot')).toBeNull()
    expect(screen.getByTestId('sandbox-action-stop')).toBeTruthy()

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
          deviceName: 'thumper',
        }}
        metadata={kvmDesktopFixture}
      />,
    )
    fireEvent.click(screen.getByTestId('sandbox-action-take-control'))
    expect(screen.getByTestId('sandbox-control-banner')).toBeTruthy()
    expect(screen.getByTestId('sandbox-action-release-control')).toBeTruthy()

    fireEvent.keyDown(window, { key: 'Escape' })
    expect(screen.queryByTestId('sandbox-control-banner')).toBeNull()
    expect(screen.getByTestId('sandbox-action-take-control')).toBeTruthy()

    // Switch through Terminal, Files, and Checkpoints tabs.
    fireEvent.click(screen.getByTestId('sandbox-tab-terminal'))
    expect(screen.getByTestId('sandbox-terminal-panel')).toBeTruthy()
    fireEvent.click(screen.getByTestId('sandbox-tab-files'))
    expect(screen.getByTestId('sandbox-files-panel')).toBeTruthy()
    fireEvent.click(screen.getByTestId('sandbox-tab-checkpoints'))
    expect(screen.getByTestId('sandbox-checkpoints-panel')).toBeTruthy()

    // ABI mismatch prompt shows Disk-only cold boot and Cancel.
    rerender(
      <SandboxViewerBody
        state={createInitialSandboxViewerState({
          phase: 'abi_mismatch',
          hasCheckpoint: true,
          activeCheckpointKey: 'sandbox-checkpoint/cp-login',
          backendId: 'kvm-qemu',
          deviceName: 'thumper',
        })}
        metadata={kvmDesktopFixture}
        onAction={() => {}}
        onSelectTab={() => {}}
        onDismissChangedElsewhere={() => {}}
      />,
    )
    expect(screen.getByTestId('sandbox-abi-mismatch-view')).toBeTruthy()
    expect(screen.getByTestId('sandbox-action-cold-boot-disk')).toBeTruthy()
    expect(screen.getByTestId('sandbox-action-cancel')).toBeTruthy()

    // Failed crash view retains last display frame and serial logs.
    const failedState = createInitialSandboxViewerState({
      phase: 'failed',
      hasCheckpoint: true,
      hasCrashArtifacts: true,
      errorMessage: 'kernel panic',
      backendId: 'kvm-qemu',
      deviceName: 'thumper',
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
          deviceName: 'browser-local',
        })}
        metadata={wasiVmFixture}
        onAction={() => {}}
        onSelectTab={() => {}}
        onDismissChangedElsewhere={() => {}}
      />,
    )
    expect(screen.getByTestId('sandbox-changed-elsewhere')).toBeTruthy()
    expect(screen.getByText(/Browser wasivm display stage ready/)).toBeTruthy()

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
    expect(screen.getByText('Sandbox deleted')).toBeTruthy()
    expect(screen.queryByTestId('sandbox-action-boot')).toBeNull()
  })
})
