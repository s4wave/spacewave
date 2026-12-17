import { describe, expect, it } from 'vitest'

import type { TargetMeta } from '@s4wave/sdk/prom/prom.pb.js'

import {
  draftFromMeta,
  initialSettings,
  isScrapeUrl,
  maxIntervalSec,
  maxRetentionDays,
  parseDraft,
  reduceSettings,
} from './target-settings.js'

// meta is a target scraped every 30 seconds that keeps 7 days.
const meta: TargetMeta = {
  labels: {
    labels: [
      { name: 'instance', value: 'forge' },
      { name: 'job', value: 'node' },
    ],
  },
  scrape: {
    url: 'http://forge:9100/metrics',
    intervalMs: 30_000,
    timeoutMs: 5000,
  },
  retentionMs: 7n * 86_400_000n,
}

describe('target settings', () => {
  it('round-trips a target meta through the form fields', () => {
    const draft = draftFromMeta(meta)
    expect(draft).toEqual({
      url: 'http://forge:9100/metrics',
      intervalSec: '30',
      labels: 'instance=forge\njob=node',
      retentionDays: '7',
    })
    const parsed = parseDraft(draft, meta)
    expect(parsed).toEqual({ ok: true, meta })
  })

  it('sorts labels and keeps the fields the form does not show', () => {
    const parsed = parseDraft(
      {
        url: 'device:metrics',
        intervalSec: '60',
        labels: 'zone = a\n\njob=node\ninstance=forge',
        retentionDays: '30',
      },
      meta,
    )
    if (!parsed.ok) throw new Error(parsed.reason)
    expect(parsed.meta.labels?.labels?.map((l) => l.name)).toEqual([
      'instance',
      'job',
      'zone',
    ])
    expect(parsed.meta.scrape).toEqual({
      url: 'device:metrics',
      intervalMs: 60_000,
      timeoutMs: 5000,
    })
    expect(parsed.meta.retentionMs).toBe(30n * 86_400_000n)
  })

  it('refuses fields the op would reject', () => {
    const draft = draftFromMeta(meta)
    expect(parseDraft({ ...draft, url: 'ftp://x' }, meta).ok).toBe(false)
    expect(parseDraft({ ...draft, url: '' }, meta).ok).toBe(false)
    expect(parseDraft({ ...draft, url: '' }, {}).ok).toBe(true)
    expect(parseDraft({ ...draft, intervalSec: '0' }, meta).ok).toBe(false)
    expect(parseDraft({ ...draft, retentionDays: '1.5' }, meta).ok).toBe(false)
    expect(parseDraft({ ...draft, labels: 'bad-name=x' }, meta).ok).toBe(false)
    expect(parseDraft({ ...draft, labels: 'job=a\njob=b' }, meta)).toEqual({
      ok: false,
      reason: 'The label job appears twice.',
    })
  })

  it('accepts only scrape URLs with a host', () => {
    expect(isScrapeUrl('http://forge:9100/metrics')).toBe(true)
    expect(isScrapeUrl('https://forge/metrics')).toBe(true)
    expect(isScrapeUrl('device:metrics')).toBe(true)
    expect(isScrapeUrl('http:///metrics')).toBe(false)
    expect(isScrapeUrl('http:/metrics')).toBe(false)
    expect(isScrapeUrl('http://')).toBe(false)
    expect(isScrapeUrl('http://for ge/metrics')).toBe(false)
    expect(isScrapeUrl('ftp://forge/metrics')).toBe(false)
    const draft = draftFromMeta(meta)
    expect(parseDraft({ ...draft, url: 'http:///metrics' }, meta).ok).toBe(
      false,
    )
  })

  it('bounds the interval and retention so the stored values stay exact', () => {
    const draft = draftFromMeta(meta)
    const longest = parseDraft(
      {
        ...draft,
        intervalSec: String(maxIntervalSec),
        retentionDays: String(maxRetentionDays),
      },
      meta,
    )
    if (!longest.ok) throw new Error(longest.reason)
    expect(longest.meta.scrape?.intervalMs).toBe(maxIntervalSec * 1000)
    expect(longest.meta.scrape?.intervalMs).toBeLessThanOrEqual(0xffffffff)
    expect(longest.meta.retentionMs).toBe(
      BigInt(maxRetentionDays) * 86_400_000n,
    )
    expect(
      parseDraft({ ...draft, intervalSec: String(maxIntervalSec + 1) }, meta)
        .ok,
    ).toBe(false)
    expect(parseDraft({ ...draft, intervalSec: '4294968' }, meta).ok).toBe(
      false,
    )
    expect(
      parseDraft(
        { ...draft, retentionDays: String(maxRetentionDays + 1) },
        meta,
      ).ok,
    ).toBe(false)
    expect(parseDraft({ ...draft, retentionDays: '1e300' }, meta).ok).toBe(
      false,
    )
  })

  it('follows the World until the first edit and again after a save', () => {
    // The first edit starts the draft from the meta the World held.
    let s = reduceSettings(initialSettings, {
      kind: 'edit',
      patch: { intervalSec: '45' },
      remote: meta,
    })
    expect(s.edits?.base).toBe(meta)
    expect(s.edits?.draft.intervalSec).toBe('45')
    expect(s.edits?.draft.url).toBe('http://forge:9100/metrics')

    // A failed save keeps the draft; the next success clears the failure
    // and drops the draft.
    s = reduceSettings(s, { kind: 'saving' })
    s = reduceSettings(s, { kind: 'failed', reason: 'denied' })
    expect(s.save).toEqual({ state: 'failed', reason: 'denied' })
    expect(s.edits?.draft.intervalSec).toBe('45')
    s = reduceSettings(s, { kind: 'saving' })
    expect(reduceSettings(s, { kind: 'saved' })).toEqual(initialSettings)
  })
})
