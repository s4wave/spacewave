import { useReducer, type CSSProperties } from 'react'
import { afterEach, describe, expect, it } from 'vitest'
import { cleanup, render } from 'vitest-browser-react'

import {
  SourceSlot,
  type InspectWorkspaceSourcesResponse,
  type PreviewProviderChangeResponse,
} from '@go/github.com/s4wave/spacewave/os/sources/service/service.pb.js'
import {
  KernelConfigMode,
  SystemSourceMode,
  SystemSourceProviderKind as Kind,
} from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'
import '@s4wave/web/style/app.css'

import { authoringReducer, type AuthoringModel } from './authoring-model.js'
import { buildPanelProps, type BuildFixture } from './build-fixtures.js'
import { BuildPanel } from './BuildPanel.js'
import { phaseLabel } from './build-run.js'
import type { EditorAccess } from './editor-access.js'
import type { OSHostDevice, OSHostStatus, OSHostTransport } from './os-host.js'
import { OSHostContext, type OSHostState } from './os-host-context.js'
import { OSEditorHarness } from './OSEditorHarness.js'
import {
  buildrootCatalog,
  linuxCatalog,
  linuxPin,
  loaded,
  model,
  previewPin,
  resolved,
  wireguard,
} from './os-editor-fixtures.js'
import type { OSEditorTab } from './OSEditorView.js'
import {
  initialSources,
  sourcesReducer,
  type SourcesEvent,
} from './sources-model.js'
import { SystemSources } from './SystemSources.js'
import type { SourcesInspect } from './useSystemSources.js'

// The layout checks run in a real engine (Chromium here, WebKit through the
// same file) at a wide and a narrow pane, because the pane container queries
// decide the editor's columns.

const widths = [1280, 520]

// resolvedDraft is a Linux draft the Worker resolved and verified, as a
// final evaluation or a preview.
function resolvedDraft(preview = false) {
  const edited = model({ type: 'editSymbol', edit: wireguard })
  return authoringReducer(edited, {
    type: 'solved',
    state: resolved(
      edited.draftRevision,
      true,
      preview ? previewPin : linuxPin,
    ),
  })
}

// built is the Build view of fixture f, as the editor's build tab draws it.
function built(f: BuildFixture) {
  const p = buildPanelProps(f)
  return { phase: p.phase, jobKey: 'job-1', view: <BuildPanel {...p} /> }
}

// PaneState draws a model other than the resolved draft, offline or for a
// person short of writing.
interface PaneState {
  start?: AuthoringModel
  online?: boolean
  access?: EditorAccess
  host?: OSHostState
}

async function renderPane(
  width: number,
  tab: OSEditorTab,
  build?: BuildFixture,
  preview = false,
  state: PaneState = {},
) {
  const screen = await render(
    <div
      data-testid="pane"
      className="viewer-pane bg-background-primary h-(--pane-height) w-(--pane-width)"
      style={
        {
          '--pane-width': `${width}px`,
          '--pane-height': '800px',
        } as CSSProperties
      }
    >
      <OSHostContext value={state.host ?? null}>
        <OSEditorHarness
          start={state.start ?? (build ? model() : resolvedDraft(preview))}
          online={state.online}
          access={state.access}
          tab={tab}
          build={build ? built(build) : undefined}
          catalogs={
            preview
              ? {
                  linux: loaded({ ...linuxCatalog, sourcePin: previewPin }),
                  buildroot: loaded(buildrootCatalog),
                }
              : undefined
          }
        />
      </OSHostContext>
    </div>,
  )
  return { screen, pane: screen.getByTestId('pane').element() as HTMLElement }
}

// fits checks that nothing scrolls sideways and that every control has a
// name and a 24px target.
function fits(pane: HTMLElement) {
  expect(pane.scrollWidth).toBeLessThanOrEqual(pane.clientWidth)
  expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(
    window.innerWidth,
  )
  const unnamed = controls(pane)
    .filter((el) => !accessibleName(el))
    .map((el) => el.outerHTML.slice(0, 120))
  expect(unnamed, unnamed.join('\n')).toEqual([])
  const small = controls(pane)
    .filter((el) => {
      const r = target(el)
      return r.height < 24 || r.width < 24
    })
    .map(
      (el) =>
        `${accessibleName(el)} ${Math.round(target(el).width)}x${Math.round(target(el).height)}`,
    )
  expect(small, small.join('\n')).toEqual([])
}

// target is the box a press lands in: a control inside a label takes the
// label's box, since a press anywhere on the label reaches the control.
function target(el: HTMLElement): DOMRect {
  return (el.closest('label') ?? el).getBoundingClientRect()
}

// controls lists the visible interactive elements in the pane.
function controls(pane: HTMLElement): HTMLElement[] {
  return [
    ...pane.querySelectorAll<HTMLElement>(
      'button, input, select, textarea, [role="radio"], [role="tab"]',
    ),
  ].filter((el) => {
    const r = el.getBoundingClientRect()
    return r.width > 0 && r.height > 0 && !(el as HTMLInputElement).hidden
  })
}

// accessibleName approximates the name a screen reader reads for a control.
function accessibleName(el: HTMLElement): string {
  const label = el.getAttribute('aria-label')
  if (label) return label
  const by = el.getAttribute('aria-labelledby')
  if (by)
    return by
      .split(' ')
      .map((id) => document.getElementById(id)?.textContent ?? '')
      .join(' ')
      .trim()
  const labels = (el as HTMLInputElement).labels
  if (labels && labels.length > 0) return labels[0].textContent?.trim() ?? ''
  return el.textContent?.trim() || el.getAttribute('title') || ''
}

describe('OSEditorView layout', () => {
  afterEach(() => {
    void cleanup()
  })

  for (const width of widths) {
    for (const tab of ['setup', 'linux'] as const) {
      it(`fits a ${width}px pane on ${tab} with named, pressable controls`, async () => {
        const { pane } = await renderPane(width, tab)
        if (tab === 'linux') {
          // Open the menu so option rows and their values draw.
          const menu = [...pane.querySelectorAll('button')].find((b) =>
            b.textContent?.includes('Networking support'),
          )
          menu?.click()
          await expect
            .poll(() => pane.querySelectorAll('.grid-cols-kconfig-row').length)
            .toBeGreaterThanOrEqual(3)
        }

        fits(pane)
      })
    }

    it(`fits a ${width}px pane on a Linux preview and labels it`, async () => {
      const { pane } = await renderPane(width, 'linux', undefined, true)
      expect(pane.textContent).toContain('(preview)')
      expect(pane.textContent).toContain('Previewed on a Worker')
      fits(pane)
    })

    it(`fits a ${width}px pane behind a newer save with both answers`, async () => {
      const draft = resolvedDraft()
      const start = authoringReducer(draft, {
        type: 'saved',
        workspace: {
          ...draft.committed,
          draftRevision: draft.committedRevision + 1n,
        },
      })
      const { pane } = await renderPane(width, 'setup', undefined, false, {
        start,
      })
      expect(pane.textContent).toContain('Saved elsewhere')
      expect(pane.textContent).toContain('Keep my changes')
      expect(pane.textContent).toContain('Discard my changes')
      const saves = [...pane.querySelectorAll('button')].filter(
        (b) => b.textContent?.trim() === 'Save',
      )
      expect(saves).toEqual([])
      fits(pane)
    })

    it(`fits a ${width}px pane offline and for a reader`, async () => {
      const offline = await renderPane(width, 'setup', undefined, false, {
        online: false,
      })
      expect(offline.pane.textContent).toContain('Save returns when its host')
      fits(offline.pane)
      await cleanup()
      const reader = await renderPane(width, 'setup', undefined, false, {
        start: model(),
        access: 'reader',
      })
      expect(reader.pane.textContent).toContain(', read only')
      fits(reader.pane)
    })

    for (const f of [
      'planned',
      'running',
      'lost',
      'failed',
      'succeeded',
      'roles',
      'ungranted',
    ] as const) {
      it(`fits a ${width}px pane on a ${f} build with named, pressable controls`, async () => {
        const { pane } = await renderPane(width, 'build', f)
        // Open the package list so its rows draw.
        pane.querySelector('details')?.setAttribute('open', '')
        const headings = [...pane.querySelectorAll('h3')].map(
          (h) => h.textContent,
        )
        expect(headings).toContain(phaseLabel[buildPanelProps(f).phase])
        fits(pane)
      })
    }

    it(`lines option values up down the list in a ${width}px pane`, async () => {
      const { pane } = await renderPane(width, 'linux')
      const menu = [...pane.querySelectorAll('button')].find((b) =>
        b.textContent?.includes('Networking support'),
      )
      menu?.click()
      await expect
        .poll(() => pane.querySelectorAll('.grid-cols-kconfig-row').length)
        .toBeGreaterThanOrEqual(3)
      const rows = [
        ...pane.querySelectorAll<HTMLElement>('.grid-cols-kconfig-row'),
      ]
      const lefts = new Set(
        rows.map((r) =>
          Math.round(
            (r.children[1] as HTMLElement).getBoundingClientRect().left,
          ),
        ),
      )
      const rights = new Set(
        rows.map((r) =>
          Math.round(
            (r.children[1] as HTMLElement).getBoundingClientRect().right,
          ),
        ),
      )
      expect([...lefts]).toHaveLength(1)
      expect([...rights]).toHaveLength(1)
    })
  }

  // The host picker also runs at a phone width, where its status wraps.
  for (const width of [...widths, 320]) {
    for (const [name, status] of hostCases) {
      it(`fits a ${width}px pane with the host picker ${name}`, async () => {
        const { pane } = await renderPane(width, 'setup', undefined, false, {
          host: hostState(status),
        })
        const region = pane.querySelector<HTMLElement>(
          'section[aria-label="OS host"]',
        )!
        const line = region.querySelector<HTMLElement>('[role="status"]')!
        expect(line.textContent).toContain(`${hostLabels[status.kind]}.`)
        const select = region.querySelector('select')
        if (select) {
          // The status line describes the picker, and on a wide pane they
          // share one row on one text baseline. Both are the same size, so
          // equal first line tops mean equal baselines.
          expect(select.getAttribute('aria-describedby')).toBe(line.id)
          expect(accessibleName(select)).toContain('OS host')
          if (width === 1280) {
            const a = region.querySelector('label > span')!.getClientRects()[0]
            const b = line.querySelector('.font-medium')!.getClientRects()[0]
            expect(Math.abs(a.top - b.top)).toBeLessThanOrEqual(1)
          }
        }
        const retry = [...region.querySelectorAll('button')].some(
          (b) => b.textContent?.trim() === 'Retry',
        )
        expect(retry).toBe(
          status.kind === 'refused' || status.kind === 'unreadable',
        )
        // The picker's row starts on the bar's inset edge.
        const bar = pane.querySelector('header')!.firstElementChild!
        expect(
          Math.abs(
            region.firstElementChild!.getBoundingClientRect().left -
              bar.getBoundingClientRect().left,
          ),
        ).toBeLessThanOrEqual(1)
        // Every word of the status stays inside the row.
        const edge = region.getBoundingClientRect().right
        for (const s of line.querySelectorAll('span'))
          for (const r of s.getClientRects())
            expect(r.right).toBeLessThanOrEqual(edge + 0.5)
        fits(pane)
      })
    }
  }
})

// prebuilt is a Spacewave OS Config whose Debian kernel is prebuilt.
const prebuilt: InspectWorkspaceSourcesResponse = {
  workspaceRevision: 4n,
  sourceMode: SystemSourceMode.SPACEWAVE_OS,
  boardAdapterProvider: Kind.SKIFFOS,
  baseRoot: {
    provider: Kind.DEBIAN,
    suite: 'bookworm',
    snapshotInput: { objectKey: 'unixfs/debian', pin: 'ab'.repeat(32) },
  },
  kernel: { provider: Kind.DEBIAN, suite: 'bookworm' },
  kernelConfigMode: KernelConfigMode.PREBUILT_PUBLISHED_CONFIG,
  showLinuxKconfig: false,
  offerSwitchToSourceKernel: true,
  targetArch: 'amd64',
  targetAbi: 'glibc',
  bootProtocol: 'efi',
}

// gentooPreview is a previewed base root change with a comparison, an
// uncarried setting and a blocking error.
const gentooPreview: PreviewProviderChangeResponse = {
  workspaceRevision: 4n,
  slot: SourceSlot.BASE_ROOT,
  previousProvider: Kind.DEBIAN,
  candidateProvider: Kind.GENTOO,
  boardAdapterProvider: Kind.SKIFFOS,
  boardPreserved: true,
  uncarriedSettings: [
    { key: 'suite', value: 'bookworm', reason: 'Gentoo has no suites' },
  ],
  comparison: {
    leftProvider: Kind.DEBIAN,
    rightProvider: Kind.GENTOO,
    addedPackages: [{ name: 'sys-apps/portage', version: '3.0.66' }],
    removedPackages: [{ name: 'apt', version: '2.6.1' }],
    changedVersions: [
      { name: 'openssl', leftVersion: '3.0.15', rightVersion: '3.3.2' },
    ],
    sizeDeltaBytes: 41943040n,
  },
  warnings: ['The kernel stays Debian bookworm.'],
  blockingErrors: ['The Gentoo snapshot has no stage3 for amd64.'],
}

const sourceOptions = {
  state: 'loaded' as const,
  items: [
    { key: 'unixfs/debian', kind: 'unixfs' as const },
    { key: 'unixfs/gentoo', kind: 'unixfs' as const },
  ],
}

const pinOptions = {
  state: 'loaded' as const,
  items: [{ pin: 'cd'.repeat(32), label: 'cdcdcdcd (today)' }],
}

// SourcesPane draws the System sources section in state s: a form open on
// the base root, a previewed change, a change gone stale or a refused read.
function SourcesPane(props: {
  inspect: SourcesInspect
  events: SourcesEvent[]
  editing?: SourceSlot
  writer?: boolean
}) {
  const [model, dispatch] = useReducer(
    sourcesReducer,
    props.events.reduce(sourcesReducer, initialSources),
  )
  const choice = { onSource: () => {}, pins: pinOptions }
  return (
    <SystemSources
      session={{ inspect: props.inspect, model, dispatch }}
      board="pc"
      savedRevision={4n}
      dirty={false}
      writer={props.writer ?? true}
      switchToSource={{ objectKey: 'repo/skiffos', pin: 'ef'.repeat(20) }}
      editing={props.editing}
      onEditing={() => {}}
      picker={{
        sources: sourceOptions,
        snapshot: { ...choice, source: sourceOptions.items[1] },
        keyring: choice,
      }}
    />
  )
}

const proposeGentoo: SourcesEvent = {
  type: 'proposed',
  slot: SourceSlot.BASE_ROOT,
  candidate: { provider: Kind.GENTOO },
  restore: false,
  revision: 4n,
}

const sourcesStates = {
  form: { events: [], editing: SourceSlot.BASE_ROOT },
  previewed: {
    events: [
      proposeGentoo,
      { type: 'previewed', seq: 1, preview: gentooPreview },
    ],
  },
  stale: {
    events: [
      proposeGentoo,
      { type: 'previewed', seq: 1, preview: gentooPreview },
      { type: 'saved', revision: 5n },
    ],
  },
  // lost: the service dropped while the save was in flight.
  lost: {
    events: [
      proposeGentoo,
      {
        type: 'previewed',
        seq: 1,
        preview: { ...gentooPreview, blockingErrors: [] },
      },
      { type: 'applyRequested', seq: 1 },
      {
        type: 'applyFailed',
        seq: 1,
        problem: {
          kind: 'unavailable',
          text: 'No Space is connected, so the providers cannot change.',
        },
      },
    ],
  },
  // reader: the person lost write access with the change open.
  reader: {
    events: [
      proposeGentoo,
      { type: 'previewed', seq: 1, preview: gentooPreview },
    ],
    writer: false,
  },
} satisfies Record<
  string,
  { events: SourcesEvent[]; editing?: SourceSlot; writer?: boolean }
>

describe('SystemSources layout', () => {
  afterEach(() => {
    void cleanup()
  })

  for (const width of widths) {
    for (const [name, s] of Object.entries(sourcesStates)) {
      it(`fits a ${width}px pane on a ${name} provider change`, async () => {
        const screen = await render(
          <div
            data-testid="pane"
            className="viewer-pane bg-background-primary w-(--pane-width) p-3"
            style={{ '--pane-width': `${width}px` } as CSSProperties}
          >
            <SourcesPane
              inspect={{ state: 'loaded', value: prebuilt }}
              events={[{ type: 'saved', revision: 4n }, ...s.events]}
              editing={'editing' in s ? s.editing : undefined}
              writer={'writer' in s ? s.writer : undefined}
            />
          </div>,
        )
        const pane = screen.getByTestId('pane').element() as HTMLElement
        const apply = [...pane.querySelectorAll('button')].find(
          (b) => b.textContent === 'Apply provider',
        )
        // A blocking error holds Apply; a stale change offers only a new
        // preview.
        if (name === 'previewed') expect(apply?.disabled).toBe(true)
        if (name === 'stale') {
          expect(apply).toBeUndefined()
          expect(pane.textContent).toContain('Preview again')
        }
        if (name === 'lost') expect(apply?.disabled).toBe(false)
        if (name === 'reader')
          // Only the facts' unlabeled copy presses remain.
          expect(
            [...pane.querySelectorAll('button')].filter((b) => b.textContent),
          ).toEqual([])
        fits(pane)
      })
    }

    it(`fits a ${width}px pane on a refused sources read`, async () => {
      const screen = await render(
        <div
          data-testid="pane"
          className="viewer-pane bg-background-primary w-(--pane-width) p-3"
          style={{ '--pane-width': `${width}px` } as CSSProperties}
        >
          <SourcesPane
            inspect={{
              state: 'failed',
              problem: {
                kind: 'unavailable',
                text: 'This Worker cannot read system sources yet. Update Spacewave to change providers.',
              },
              retry: () => {},
            }}
            events={[]}
          />
        </div>,
      )
      const pane = screen.getByTestId('pane').element() as HTMLElement
      expect(pane.querySelector('[role="alert"]')).not.toBeNull()
      fits(pane)
    })
  }
})

// The host fixtures: a ready remote host and one that is offline.
const labHost: OSHostDevice = {
  key: 'device/lab',
  label: 'Lab workstation',
  peerId: 'peer-lab',
  local: false,
  problem: '',
}
const piHost: OSHostDevice = {
  key: 'device/pi',
  label: 'Pi',
  peerId: 'peer-pi',
  local: false,
  problem: 'Pi is offline.',
}
const linked = { client: {}, released: false } as unknown as OSHostTransport

// hostCases is one picker status of each kind the editor can draw.
const hostCases: [string, OSHostStatus][] = [
  ['reading', { kind: 'reading' }],
  ['unreadable', { kind: 'unreadable', message: 'permission denied' }],
  ['with no host', { kind: 'none' }],
  ['unchosen', { kind: 'unchosen' }],
  ['removed', { kind: 'removed', key: 'device/gone' }],
  ['unavailable', { kind: 'unavailable', host: piHost }],
  ['connecting', { kind: 'connecting', host: labHost }],
  [
    'refused',
    {
      kind: 'refused',
      host: labHost,
      message: "this app cannot reach another Device's OS services yet",
    },
  ],
  ['linked', { kind: 'ready', host: labHost, connection: linked }],
]

const hostLabels: Record<OSHostStatus['kind'], string> = {
  reading: 'Reading Devices',
  unreadable: 'Could not read Devices',
  none: 'No OS host',
  unchosen: 'Choose a host',
  removed: 'Host removed',
  unavailable: 'Host unavailable',
  connecting: 'Connecting',
  refused: 'Host refused',
  ready: 'Connected',
}

// hostState is the picker state behind status: its Devices and choice.
function hostState(status: OSHostStatus): OSHostState {
  const loaded = status.kind !== 'reading' && status.kind !== 'unreadable'
  const devices =
    !loaded || status.kind === 'none'
      ? status.kind === 'none'
        ? [piHost]
        : []
      : [labHost, piHost]
  const chosen =
    status.kind === 'removed'
      ? status.key
      : 'host' in status
        ? status.host.key
        : ''
  return { status, devices, chosen, choose: () => {}, retry: () => {} }
}
