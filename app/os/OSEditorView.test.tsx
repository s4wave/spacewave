import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import {
  DiagnosticSeverity,
  KconfigDomain,
} from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'
import type { SolveState } from '@go/github.com/s4wave/spacewave/os/workspace/authoring.pb.js'

import { authoringReducer } from './authoring-model.js'
import { OSEditorHarness as Harness } from './OSEditorHarness.js'
import {
  buildrootCatalog,
  linuxCatalog,
  loaded,
  model,
  previewPin,
  resolved,
  wireguard,
} from './os-editor-fixtures.js'

describe('OSEditorView', () => {
  afterEach(() => cleanup())

  it('edits Setup as drafts that wait for a Worker before Save', async () => {
    const user = userEvent.setup()
    render(<Harness start={model()} />)

    // A clean saved OS Config has no Save; building lives in the Build view.
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()

    // A layer from the source is previewed before it joins the draft.
    await user.click(screen.getByRole('button', { name: 'Add apps/docker' }))
    const proposal = screen.getByRole('region', { name: 'Proposed layers' })
    expect(within(proposal).getByRole('definition').textContent).toBe(
      'apps/docker',
    )
    await user.click(
      within(proposal).getByRole('button', { name: 'Apply layers' }),
    )
    expect(screen.queryByRole('region', { name: 'Proposed layers' })).toBeNull()

    // Each Setup change is a new draft the Worker must resolve.
    await user.type(screen.getByLabelText('Package tree key'), 'os/pkg/jq')
    await user.click(screen.getByRole('button', { name: 'Add package' }))
    await user.click(screen.getByText('Rehearse in a VM before signing'))
    expect(screen.getByText(/^Resolving draft \d+/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    expect(
      screen.getAllByRole('button', { name: 'Discard' }).length,
    ).toBeGreaterThan(0)
  })

  it('previews dependencies, order and removal before a layer change', async () => {
    const user = userEvent.setup()
    render(<Harness start={model()} />)

    // The source's layers show what each needs.
    const source = screen.getByRole('list', { name: 'Layers in this source' })
    expect(within(source).getByText('Needs pi/common')).toBeTruthy()

    // A move that keeps the merge order says so.
    await user.click(screen.getByLabelText('Move virt/qemu up'))
    expect(screen.getByText('The merge order stays the same.')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: 'Cancel' }))

    // Removing a layer drops it and the dependency nothing else needs.
    await user.click(screen.getByLabelText('Remove virt/qemu'))
    const impact = screen.getByRole('definition')
    expect(impact.textContent).toBe('util/kernel, virt/qemu')
    await user.click(screen.getByRole('button', { name: 'Cancel' }))

    // A cycle blocks Apply and names the layers in it.
    await user.click(screen.getByRole('button', { name: 'Add loop/a' }))
    expect(screen.getByText(/cannot be merged/)).toBeTruthy()
    expect(screen.getByText(/loop\/a -> loop\/b -> loop\/a/)).toBeTruthy()
    expect(
      (
        screen.getByRole('button', {
          name: 'Apply layers',
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true)
  })

  it('refuses a layer chosen twice and states a failed layer read', async () => {
    const user = userEvent.setup()
    const twice = model({
      type: 'editWorkspace',
      workspace: {
        ...model().workspace,
        layers: [{ name: 'intel/x64' }, { name: 'intel/x64' }],
      },
    })
    const { unmount } = render(<Harness start={twice} />)
    expect(screen.getAllByText('Chosen twice').length).toBe(2)
    await user.click(screen.getAllByLabelText('Move intel/x64 down')[0])
    expect(screen.getByText(/intel\/x64 is chosen more than once/)).toBeTruthy()
    unmount()

    render(
      <Harness
        start={model()}
        importing={{
          kind: 'failed',
          seq: 1,
          job: { request: {}, replace: false },
          problem: {
            kind: 'pinMismatch',
            text: 'The source changed since this OS Config pinned it.',
          },
        }}
      />,
    )
    expect(screen.getByRole('alert').textContent).toContain(
      'The source changed since this OS Config pinned it.',
    )
  })

  it('offers Save only for a verified answer to the active draft', () => {
    const edited = model({ type: 'editSymbol', edit: wireguard })
    render(
      <Harness
        start={authoringReducer(edited, {
          type: 'solved',
          state: resolved(edited.draftRevision, false),
        })}
      />,
    )
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    expect(screen.getByText(/could not confirm the saved/)).toBeTruthy()
    cleanup()

    // An answer for an older draft never turns Save on.
    const late = authoringReducer(
      authoringReducer(edited, {
        type: 'editSymbol',
        edit: { ...wireguard, value: 'y' },
      }),
      { type: 'solved', state: resolved(edited.draftRevision, true) },
    )
    render(<Harness start={late} />)
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    cleanup()

    render(
      <Harness
        start={authoringReducer(edited, {
          type: 'solved',
          state: resolved(edited.draftRevision, true),
        })}
      />,
    )
    expect(
      screen.getAllByRole('button', { name: 'Save' }).length,
    ).toBeGreaterThan(0)
  })

  it('keeps the draft and says so when no Worker answers', () => {
    const m = model(
      { type: 'editSymbol', edit: wireguard },
      {
        type: 'workerLost',
        revision: 1n,
        reason: 'no Worker is connected to this Space',
      },
    )
    render(<Harness start={m} />)
    expect(screen.getByText('No Worker online')).toBeTruthy()
    expect(screen.getByText(/Your\s+draft is kept/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
  })

  it('shows the Build view in its tab and the build phase in the chip', () => {
    const build = {
      phase: 'verifying' as const,
      jobKey: 'forge/job/os-build-lab',
      view: <p>Build view here</p>,
    }
    const { unmount } = render(<Harness start={model()} build={build} />)
    expect(screen.getByText('Verifying outputs')).toBeTruthy()
    expect(screen.queryByText(/succeeded/i)).toBeNull()
    expect(screen.queryByText('Build view here')).toBeNull()

    unmount()
    render(<Harness start={model()} build={build} tab="build" />)
    expect(screen.getByText('Build view here')).toBeTruthy()
  })

  it('shows Linux provenance and sets a blocked option with its prerequisite', async () => {
    const user = userEvent.setup()
    const onEdit = vi.fn()
    render(<Harness start={model()} tab="linux" onEdit={onEdit} />)
    expect(
      screen.getByText(/Pinned Linux 6\.12\.4 for x86_64 \(final\)/),
    ).toBeTruthy()
    expect(screen.queryByText(/^Preview:/)).toBeNull()

    // The shadowed option lists every assignment in merge order.
    await user.click(screen.getByRole('button', { name: /Networking support/ }))
    await user.click(screen.getByRole('button', { name: /^CONFIG_WIRELESS/ }))
    const setBy = screen.getByRole('region', { name: 'Set by' })
    const rows = within(setBy).getAllByRole('listitem')
    expect(rows.map((r) => r.textContent)).toEqual([
      'base/pre configs-base/pre/kernel/wifi:1 replaced by virt/qemuy',
      'virt/qemu configs/virt/qemu/kernel/qemu:7is not set',
    ])

    // The blocked option says why and sets its prerequisite in one change.
    await user.click(screen.getByRole('button', { name: /^CONFIG_CFG80211/ }))
    expect(
      screen.getByText(/Kconfig turns this option off because/),
    ).toBeTruthy()
    await user.click(
      screen.getByRole('button', {
        name: 'Set its prerequisite and CONFIG_CFG80211=m',
      }),
    )
    expect(onEdit).toHaveBeenLastCalledWith([
      {
        domain: KconfigDomain.LINUX,
        symbolName: 'CONFIG_WIRELESS',
        value: 'y',
      },
      {
        domain: KconfigDomain.LINUX,
        symbolName: 'CONFIG_CFG80211',
        value: 'm',
      },
    ])

    // A tristate takes m, and the draft resolves before Save.
    await user.click(
      within(
        screen.getByRole('radiogroup', { name: 'CONFIG_WIREGUARD value' }),
      ).getByRole('radio', { name: 'm' }),
    )
    expect(onEdit).toHaveBeenLastCalledWith([wireguard])
    expect(screen.getByText('Resolving')).toBeTruthy()
  })

  it('draws the resolved fragment and its pulled in options', () => {
    const edited = model({ type: 'editSymbol', edit: wireguard })
    render(
      <Harness
        start={authoringReducer(edited, {
          type: 'solved',
          state: resolved(edited.draftRevision, true),
        })}
        tab="linux"
      />,
    )
    const res = screen.getByRole('region', { name: 'Linux kernel resolution' })
    expect(
      within(res).getByLabelText('Linux kernel fragment').textContent,
    ).toBe('CONFIG_WIREGUARD=m\n')
    expect(
      within(res).getByText('Kconfig select, from CONFIG_WIREGUARD'),
    ).toBeTruthy()
    expect(
      within(res).getByText(
        'The fragment reproduces the resolved configuration.',
      ),
    ).toBeTruthy()
    expect(screen.getByText('Resolved')).toBeTruthy()
  })

  it('labels a Linux preview apart from the final configuration', () => {
    const edited = model({ type: 'editSymbol', edit: wireguard })
    render(
      <Harness
        start={authoringReducer(edited, {
          type: 'solved',
          state: resolved(edited.draftRevision, true, previewPin),
        })}
        catalogs={{
          linux: loaded({ ...linuxCatalog, sourcePin: previewPin }),
          buildroot: loaded(buildrootCatalog),
        }}
        tab="linux"
      />,
    )
    expect(
      screen.getByText(/Pinned Linux 6\.12\.4 for x86_64 \(preview\)/),
    ).toBeTruthy()
    expect(screen.getByText(/^Preview: this Worker has no pinned/)).toBeTruthy()
    const res = screen.getByRole('region', { name: 'Linux kernel resolution' })
    expect(
      within(res).getByRole('heading', { name: 'Previewed on a Worker' }),
    ).toBeTruthy()
    expect(
      within(res).getByText(/A preview, not the final board configuration/),
    ).toBeTruthy()
    expect(
      within(res).getByText('Linux 6.12.4 for x86_64 (preview)'),
    ).toBeTruthy()
    // The chip never reads plain Resolved for a preview.
    expect(screen.getByText('Resolved as preview')).toBeTruthy()
    expect(screen.queryByText('Resolved')).toBeNull()
  })

  it('opens a Buildroot option from a diagnostic and states a catalog failure', async () => {
    const user = userEvent.setup()
    const onTab = vi.fn()
    const retry = vi.fn()
    const failed: SolveState = {
      draftRevision: 1n,
      state: {
        case: 'failed',
        value: {
          message: 'Buildroot rejected the draft',
          diagnostics: [
            {
              severity: DiagnosticSeverity.ERROR,
              symbolName: 'BR2_PACKAGE_JQ',
              message: 'jq needs a toolchain with C++',
            },
          ],
        },
      },
    }
    render(
      <Harness
        start={model(
          { type: 'editSymbol', edit: wireguard },
          { type: 'solved', state: failed },
        )}
        tab="linux"
        onTab={onTab}
        catalogs={{
          linux: loaded(linuxCatalog),
          buildroot: {
            state: 'failed',
            message: 'the Worker has no Buildroot source pinned',
            retry,
          },
        }}
      />,
    )
    expect(screen.getByText('Resolve failed')).toBeTruthy()
    expect(
      screen.getAllByRole('button', { name: 'Resolve again' }).length,
    ).toBeGreaterThan(0)

    await user.click(screen.getByRole('button', { name: 'BR2_PACKAGE_JQ' }))
    expect(onTab).toHaveBeenCalledWith('buildroot')
    expect(screen.getByText('Catalog failed')).toBeTruthy()
    expect(
      screen.getByText(
        /Could not load the Buildroot catalog: the Worker has no Buildroot source pinned/,
      ),
    ).toBeTruthy()
  })
})
