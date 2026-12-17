import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { TargetMeta, type TargetInfo } from '@s4wave/sdk/prom/prom.pb.js'

import { PromTargetSettingsForm } from './PromTargetSettingsForm.js'
import { PromTargetView } from './PromTargetView.js'
import { formatClock } from './prom-view.js'
import { targetAction, targetState } from './target-state.js'

// scrapedMs is when thumper last scraped the target.
const scrapedMs = Date.UTC(2026, 10, 14, 21, 14)

// info is a target thumper scrapes.
const info: TargetInfo = {
  meta: {
    labels: { labels: [{ name: 'job', value: 'node' }] },
    scrape: { url: 'http://forge:9100/metrics', intervalMs: 15_000 },
  },
  status: {
    up: true,
    lastScrapeMs: BigInt(scrapedMs),
    devicePeerId: 'thumper',
    commitWindowMs: 60_000,
  },
}

// deviceName names thumper and this Device.
function deviceName(peerId: string) {
  return peerId === 'me' ? 'this Device' : peerId
}

describe('PromTargetView', () => {
  afterEach(cleanup)

  it('says the scraping Device left the Space and offers the Unapproved action', () => {
    const state = targetState(info, false, 'me', scrapedMs, new Set(['me']))
    const onAction = vi.fn()
    render(
      <PromTargetView
        objectKey="prom/target/forge"
        info={info}
        state={state}
        action={targetAction(state, false, true)}
        deviceName={deviceName}
        nowMs={scrapedMs}
        saving={false}
        saveError={null}
        onAction={onAction}
      />,
    )

    expect(
      screen.getByText(
        'thumper left this Space; no Device scrapes this target.',
      ),
    ).toBeDefined()
    expect(screen.getByText('Left')).toBeDefined()
    fireEvent.click(
      screen.getByRole('button', { name: 'Scrape from this Device' }),
    )
    expect(onAction).toHaveBeenCalledTimes(1)
  })

  it('notes the synced samples offline and disables its writes', () => {
    const state = targetState(info, false, 'me', scrapedMs)
    render(
      <PromTargetView
        objectKey="prom/target/forge"
        info={info}
        state={state}
        action="take-over"
        deviceName={deviceName}
        nowMs={scrapedMs}
        saving={false}
        saveError={null}
        onAction={vi.fn()}
        online={false}
        onEditSettings={vi.fn()}
      />,
    )

    expect(
      screen.getByText(
        `Offline: showing samples synced until ${formatClock(scrapedMs)}`,
      ),
    ).toBeDefined()
    expect(
      (
        screen.getByRole('button', {
          name: 'Scrape from this Device instead',
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true)
    expect(
      (
        screen.getByRole('button', {
          name: 'Edit settings',
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true)
  })

  it('offers Edit settings only to a writer', () => {
    const state = targetState(info, false, 'me', scrapedMs)
    const view = render(
      <PromTargetView
        objectKey="prom/target/forge"
        info={info}
        state={state}
        action={null}
        deviceName={deviceName}
        nowMs={scrapedMs}
        saving={false}
        saveError={null}
        onAction={vi.fn()}
      />,
    )
    expect(screen.queryByRole('button', { name: 'Edit settings' })).toBeNull()

    const onEdit = vi.fn()
    view.rerender(
      <PromTargetView
        objectKey="prom/target/forge"
        info={info}
        state={state}
        action={null}
        deviceName={deviceName}
        nowMs={scrapedMs}
        saving={false}
        saveError={null}
        onAction={vi.fn()}
        onEditSettings={onEdit}
      />,
    )
    fireEvent.click(screen.getByRole('button', { name: 'Edit settings' }))
    expect(onEdit).toHaveBeenCalledTimes(1)
  })
})

describe('PromTargetSettingsForm', () => {
  afterEach(cleanup)

  // field returns the input labelled name.
  function field(name: string) {
    return screen.getByLabelText(name) as HTMLInputElement
  }

  it('follows remote changes until the writer edits', () => {
    const view = render(
      <PromTargetSettingsForm
        meta={info.meta}
        online={true}
        onSave={vi.fn()}
        onClose={vi.fn()}
      />,
    )
    expect(field('Every (seconds)').value).toBe('15')

    // Another member sets a 30 second interval: the untouched form shows it.
    const remote: TargetMeta = {
      ...info.meta,
      scrape: { ...info.meta?.scrape, intervalMs: 30_000 },
    }
    view.rerender(
      <PromTargetSettingsForm
        meta={remote}
        online={true}
        onSave={vi.fn()}
        onClose={vi.fn()}
      />,
    )
    expect(field('Every (seconds)').value).toBe('30')

    // Once the writer types, a remote change keeps the draft and says so.
    fireEvent.change(field('Keeps (days)'), { target: { value: '9' } })
    view.rerender(
      <PromTargetSettingsForm
        meta={{ ...remote, retentionMs: 86_400_000n }}
        online={true}
        onSave={vi.fn()}
        onClose={vi.fn()}
      />,
    )
    expect(field('Keeps (days)').value).toBe('9')
    expect(
      screen.getByText(/Another member changed these settings/),
    ).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: 'Show their settings' }))
    expect(field('Keeps (days)').value).toBe('1')
  })

  it('saves the edited meta, showing a failure until the retry lands', async () => {
    const onSave = vi
      .fn<(meta: TargetMeta) => Promise<void>>()
      .mockRejectedValueOnce(new Error('permission denied'))
      .mockResolvedValueOnce(undefined)
    const onClose = vi.fn()
    render(
      <PromTargetSettingsForm
        meta={info.meta}
        online={true}
        onSave={onSave}
        onClose={onClose}
      />,
    )
    const save = () => screen.getByRole('button', { name: /^(Save|Retry)$/ })
    expect((save() as HTMLButtonElement).disabled).toBe(true)

    // The first save fails and keeps the draft with the reason.
    fireEvent.change(screen.getByLabelText(/^Labels/), {
      target: { value: 'job=node\ninstance=forge' },
    })
    await act(async () => {
      fireEvent.click(save())
    })
    expect(screen.getByText('Could not save: permission denied.')).toBeDefined()
    expect(onSave.mock.calls[0][0].labels?.labels?.map((l) => l.name)).toEqual([
      'instance',
      'job',
    ])

    // The retry lands, clears the failure and closes the form.
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    })
    expect(screen.queryByText(/Could not save/)).toBeNull()
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('keeps a remote change from resetting a save under way', async () => {
    // The writer edits, another member changes the target, and the save
    // starts and has not landed.
    let land: () => void = () => {}
    const onSave = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          land = resolve
        }),
    )
    const view = render(
      <PromTargetSettingsForm
        meta={info.meta}
        online={true}
        onSave={onSave}
        onClose={vi.fn()}
      />,
    )
    fireEvent.change(field('Keeps (days)'), { target: { value: '9' } })
    view.rerender(
      <PromTargetSettingsForm
        meta={{ ...info.meta, retentionMs: 86_400_000n }}
        online={true}
        onSave={onSave}
        onClose={vi.fn()}
      />,
    )
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))

    // Show their settings is disabled until the save lands.
    const reset = screen.getByRole('button', {
      name: 'Show their settings',
    }) as HTMLButtonElement
    expect(reset.disabled).toBe(true)
    await act(async () => land())
  })

  it('disables its fields while offline', () => {
    render(
      <PromTargetSettingsForm
        meta={info.meta}
        online={false}
        onSave={vi.fn()}
        onClose={vi.fn()}
      />,
    )
    expect(field('URL').disabled).toBe(true)
    expect(
      screen.getByText('Saving returns once this Device is online.'),
    ).toBeDefined()
  })
})
