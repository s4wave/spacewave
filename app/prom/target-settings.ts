import type { Label, TargetMeta } from '@s4wave/sdk/prom/prom.pb.js'

// dayMs is one day in milliseconds.
const dayMs = 86_400_000

// defaultIntervalMs and defaultRetentionMs are what a zero field means.
const defaultIntervalMs = 15_000
const defaultRetentionMs = 15 * dayMs

// maxIntervalSec bounds the interval to one day, well inside the uint32
// milliseconds the scrape config stores.
export const maxIntervalSec = 86_400

// maxRetentionDays bounds the retention to 100 years, so the uint64
// milliseconds stay exact.
export const maxRetentionDays = 36_500

// labelNamePattern matches a Prometheus label name, as the op checks it.
const labelNamePattern = /^[a-zA-Z_][a-zA-Z0-9_]*$/

// SettingsDraft is the text of the target settings form's fields.
export interface SettingsDraft {
  url: string
  intervalSec: string
  // labels holds one name=value pair per line.
  labels: string
  retentionDays: string
}

// draftFromMeta writes a target's meta as the settings form's fields.
export function draftFromMeta(meta: TargetMeta | undefined): SettingsDraft {
  const intervalMs = meta?.scrape?.intervalMs || defaultIntervalMs
  const retentionMs = Number(meta?.retentionMs ?? 0n) || defaultRetentionMs
  return {
    url: meta?.scrape?.url ?? '',
    intervalSec: String(intervalMs / 1000),
    labels: (meta?.labels?.labels ?? [])
      .map((l) => `${l.name ?? ''}=${l.value ?? ''}`)
      .join('\n'),
    retentionDays: String(Math.round(retentionMs / dayMs)),
  }
}

// ParsedSettings is the meta a draft stores, or the first reason it cannot.
export type ParsedSettings =
  | { ok: true; meta: TargetMeta }
  | { ok: false; reason: string }

// parseDraft reads the draft into the meta that replaces base. Fields the
// form does not show, such as the scrape timeout, keep base's values. A
// target that had no URL may keep none; one that had a URL needs one.
export function parseDraft(
  draft: SettingsDraft,
  base: TargetMeta | undefined,
): ParsedSettings {
  const url = draft.url.trim()
  if (url === '' ? !!base?.scrape?.url : !isScrapeUrl(url)) {
    return {
      ok: false,
      reason:
        'The URL is http:// or https:// with a host, or is device:metrics.',
    }
  }
  const intervalSec = Number(draft.intervalSec.trim())
  if (
    !Number.isInteger(intervalSec) ||
    intervalSec < 1 ||
    intervalSec > maxIntervalSec
  ) {
    return {
      ok: false,
      reason: `Every is a whole number of seconds from 1 to ${maxIntervalSec}.`,
    }
  }
  const retentionDays = Number(draft.retentionDays.trim())
  if (
    !Number.isInteger(retentionDays) ||
    retentionDays < 1 ||
    retentionDays > maxRetentionDays
  ) {
    return {
      ok: false,
      reason: `Keeps is a whole number of days from 1 to ${maxRetentionDays}.`,
    }
  }
  const labels = parseLabels(draft.labels)
  if (!Array.isArray(labels)) return { ok: false, reason: labels.reason }
  return {
    ok: true,
    meta: {
      ...base,
      labels: { labels },
      scrape: { ...base?.scrape, url, intervalMs: intervalSec * 1000 },
      retentionMs: BigInt(retentionDays) * BigInt(dayMs),
    },
  }
}

// isScrapeUrl reports whether url is device:metrics or an http or https URL
// with a host, as the op's URL check accepts it. The URL parser fills in a
// host for forms such as http:///metrics, so the text itself must name the
// host right after the scheme's slashes.
export function isScrapeUrl(url: string): boolean {
  if (url === 'device:metrics') return true
  if (/\s/.test(url) || !/^https?:\/\/[^/?#]/.test(url)) return false
  try {
    const u = new URL(url)
    return (u.protocol === 'http:' || u.protocol === 'https:') && !!u.hostname
  } catch {
    return false
  }
}

// parseLabels reads name=value lines into labels sorted by name, the order
// the op requires. Blank lines are skipped.
function parseLabels(text: string): Label[] | { reason: string } {
  const labels: Label[] = []
  const seen = new Set<string>()
  for (const raw of text.split('\n')) {
    const line = raw.trim()
    if (line === '') continue
    const eq = line.indexOf('=')
    const name = eq < 0 ? line : line.slice(0, eq).trim()
    if (eq < 0 || !labelNamePattern.test(name)) {
      return { reason: `"${line}" is not a label: write name=value.` }
    }
    if (seen.has(name)) return { reason: `The label ${name} appears twice.` }
    seen.add(name)
    labels.push({ name, value: line.slice(eq + 1).trim() })
  }
  labels.sort((a, b) => ((a.name ?? '') < (b.name ?? '') ? -1 : 1))
  return labels
}

// Settings is the state of the target settings form. edits is null while
// the form shows the target's meta as the World holds it, so another
// member's change shows at once. Once the writer types, edits holds the
// draft and base the meta it started from.
export type Settings = {
  edits: { draft: SettingsDraft; base: TargetMeta | undefined } | null
  save:
    | { state: 'idle' }
    | { state: 'saving' }
    | { state: 'failed'; reason: string }
}

// SettingsEvent moves the settings form between states.
export type SettingsEvent =
  | {
      kind: 'edit'
      patch: Partial<SettingsDraft>
      remote: TargetMeta | undefined
    }
  | { kind: 'saving' }
  | { kind: 'saved' }
  | { kind: 'failed'; reason: string }
  | { kind: 'reset' }

// initialSettings shows the World's meta with no write under way.
export const initialSettings: Settings = {
  edits: null,
  save: { state: 'idle' },
}

// reduceSettings applies one event to the settings form. The first edit
// starts the draft from the remote meta. A save that lands drops the draft,
// so the form follows the World again, and clears the last failure.
export function reduceSettings(s: Settings, ev: SettingsEvent): Settings {
  switch (ev.kind) {
    case 'edit': {
      const edits = s.edits ?? {
        draft: draftFromMeta(ev.remote),
        base: ev.remote,
      }
      return {
        ...s,
        edits: { ...edits, draft: { ...edits.draft, ...ev.patch } },
      }
    }
    case 'saving':
      return { ...s, save: { state: 'saving' } }
    case 'saved':
      return initialSettings
    case 'failed':
      return { ...s, save: { state: 'failed', reason: ev.reason } }
    case 'reset':
      return initialSettings
  }
}
