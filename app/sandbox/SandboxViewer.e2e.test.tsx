import { expect, test } from 'vitest'
import { page } from 'vitest/browser'
import { render } from 'vitest-browser-react'

import { SandboxViewerBody } from './SandboxViewerBody.js'
import {
  checkSandboxViewerInvariants,
  createInitialSandboxViewerState,
  shownActions,
  type SandboxFixtureMetadata,
  type SandboxViewerActionId,
  type SandboxViewerPhase,
} from './state.js'

const VIEWPORTS: Array<{ name: string; width: number; height: number }> = [
  { name: 'wide-desktop', width: 1280, height: 800 },
  { name: 'narrow-column', width: 420, height: 720 },
  { name: 'short-wide-strip', width: 720, height: 360 },
  { name: 'small-tile', width: 360, height: 360 },
]

const PHASES: SandboxViewerPhase[] = [
  'dormant',
  'waiting_device',
  'booting',
  'running_watch',
  'running_control',
  'snapshotting',
  'abi_mismatch',
  'failed',
]

const FIXTURES: Array<{ label: string; metadata: SandboxFixtureMetadata }> = [
  {
    label: 'kvm-desktop',
    metadata: {
      name: 'Spacewave OS Desktop VM',
      backendId: 'kvm-qemu',
      isolationFloor: 'Hardware KVM VM',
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
        'sandbox-checkpoint/cp-login': {
          label: 'Logged in',
          createdAt: new Date('2026-12-11T16:05:00Z'),
          crash: false,
        },
      },
      errorMessage: 'guest kernel panic',
      crashLogText: '[   12.401] Kernel panic - not syncing: VFS root',
      lastFrameLabel: 'Last Wayland desktop frame (1280x800)',
      terminalLines: ['$ spacewave status', 'Space connected'],
    },
  },
  {
    label: 'browser-wasivm',
    metadata: {
      name: 'Browser WasiVM',
      backendId: 'wasm-vm',
      engine: 'wasivm',
      isolationFloor: 'WebAssembly VM',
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
      checkpoints: {
        'sandbox-checkpoint/cp-wasm-1': {
          label: '',
          createdAt: new Date('2026-12-10T09:30:00Z'),
          crash: false,
        },
      },
      errorMessage: 'wasm trap: unreachable',
      crashLogText: 'wasm trap: unreachable in /bin/sh',
      lastFrameLabel: 'Last WasiVM compositor frame (640x480)',
      terminalLines: ['/bin/sh # ls /src'],
    },
  },
]

// ACTION_NAMES is the bar press label for each spec action.
const ACTION_NAMES: Record<SandboxViewerActionId, string> = {
  boot: 'Boot',
  cold_boot_disk: 'Boot from disk',
  take_control: 'Take control',
  release_control: 'Release control',
  snapshot: 'Save checkpoint',
  restore: 'Restore',
  cancel: 'Cancel',
  stop: 'Stop',
}

function assertNoOverflowOrOverlap(container: HTMLElement, context: string) {
  const root = container.querySelector(
    '[data-testid="sandbox-viewer-root"]',
  ) as HTMLElement | null
  expect(root, `${context}: missing root`).not.toBeNull()
  if (!root) return

  // Zero horizontal overflow at the viewer root.
  expect(
    root.scrollWidth,
    `${context}: horizontal overflow (${root.scrollWidth} > ${root.clientWidth})`,
  ).toBeLessThanOrEqual(root.clientWidth + 1)

  // Every action button fits inside the container and does not overlap siblings.
  const rootRect = root.getBoundingClientRect()
  // The bar folds presses with display:none at narrow pane widths, so only
  // rendered buttons are measured.
  const buttons = Array.from(
    root.querySelectorAll<HTMLButtonElement>('button'),
  ).filter((btn) => btn.getClientRects().length > 0)
  const rects = buttons.map((btn) => ({
    label: btn.getAttribute('aria-label') ?? btn.textContent?.trim() ?? '',
    rect: btn.getBoundingClientRect(),
  }))
  for (const { label, rect } of rects) {
    expect(
      rect.width,
      `${context}: button "${label}" zero width`,
    ).toBeGreaterThan(0)
    expect(
      rect.height,
      `${context}: button "${label}" zero height`,
    ).toBeGreaterThan(0)
    expect(
      rect.left,
      `${context}: button "${label}" clipped left`,
    ).toBeGreaterThanOrEqual(rootRect.left - 1)
    expect(
      rect.right,
      `${context}: button "${label}" clipped right`,
    ).toBeLessThanOrEqual(rootRect.right + 1)
  }
  for (let i = 0; i < rects.length; i++) {
    for (let j = i + 1; j < rects.length; j++) {
      const a = rects[i].rect
      const b = rects[j].rect
      const overlapX = Math.min(a.right, b.right) - Math.max(a.left, b.left)
      const overlapY = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top)
      expect(
        overlapX > 1 && overlapY > 1,
        `${context}: buttons "${rects[i].label}" and "${rects[j].label}" overlap`,
      ).toBe(false)
    }
  }
}

for (const fixture of FIXTURES) {
  test(`${fixture.label}: responsive layout and TLA+ controls across all viewports and phases`, async () => {
    for (const vp of VIEWPORTS) {
      await page.viewport(vp.width, vp.height)
      for (const phase of PHASES) {
        const state = createInitialSandboxViewerState({
          phase,
          hasCheckpoint: true,
          hasCrashArtifacts: phase === 'failed',
          checkpointKeys: Object.keys(fixture.metadata.checkpoints),
          errorMessage:
            phase === 'failed' || phase === 'abi_mismatch'
              ? fixture.metadata.errorMessage
              : '',
          backendId: fixture.metadata.backendId,
          deviceKey: 'devices/c4e5291db90568404a89b5b1ebf921cd',
        })
        expect(checkSandboxViewerInvariants(state)).toEqual([])

        const screen = await render(
          <div className="viewer-pane h-screen w-screen overflow-hidden">
            <SandboxViewerBody
              state={state}
              metadata={fixture.metadata}
              onAction={() => {}}
              onSelectTab={() => {}}
              onDismissChangedElsewhere={() => {}}
            />
          </div>,
        )

        const expectedActions = shownActions(state)
        const names = Array.from(
          screen.container.querySelectorAll('button'),
        ).map(
          (btn) => btn.getAttribute('aria-label') ?? btn.textContent?.trim(),
        )
        for (const action of expectedActions) {
          const name = ACTION_NAMES[action]
          expect(
            names.includes(name),
            `${fixture.label} ${vp.name} ${phase}: missing ${name}`,
          ).toBe(true)
        }

        assertNoOverflowOrOverlap(
          screen.container,
          `${fixture.label}/${vp.name}/${phase}`,
        )
        await screen.unmount()
      }
    }
  })
}
