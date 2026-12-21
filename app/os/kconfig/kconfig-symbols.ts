import {
  KconfigDomain,
  SymbolType,
  ValueOrigin,
  type AssignmentRecord,
  type DomainCatalog,
  type DomainResolution,
  type KconfigEdit,
  type SourcePin,
  type SymbolEntry,
} from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'

// The Kconfig editor's reading of one domain: the catalog of the pinned
// source, the Worker's resolution of the draft, and the person's edits. The
// browser never evaluates Kconfig; every value it shows comes from the
// catalog or a Worker's resolution, and an edit only records what the person
// asked for.

// A Worker tags a Linux evaluation with the source id linux when it ran
// with the board's pinned Buildroot cross toolchain, which matches the
// built kernel's configuration, and linux-preview when it had none and used
// its own compiler, so options that probe the compiler can differ.
const linuxFinalId = 'linux'
const linuxPreviewId = 'linux-preview'

/** isLinuxPreview reports a pin of a Linux preview evaluation. */
export function isLinuxPreview(pin: SourcePin | undefined): boolean {
  return pin?.sourceId === linuxPreviewId
}

/**
 * pinLabel names a pinned source for a person: its name, revision and
 * architecture, and for Linux whether the evaluation is a preview or final.
 */
export function pinLabel(pin: SourcePin | undefined, label: string): string {
  if (!pin?.revision) return label
  const id = pin.sourceId ?? ''
  const linux = id === linuxFinalId || id === linuxPreviewId
  const name = linux ? 'Linux' : id || label
  const arch = pin.arch ? ` for ${pin.arch}` : ''
  const kind =
    id === linuxPreviewId ? ' (preview)' : id === linuxFinalId ? ' (final)' : ''
  return `${name} ${pin.revision}${arch}${kind}`
}

/** domainLabel names a Kconfig domain in the person's words. */
export function domainLabel(domain: KconfigDomain): string {
  switch (domain) {
    case KconfigDomain.LINUX:
      return 'Linux kernel'
    case KconfigDomain.BUILDROOT:
      return 'Buildroot'
    case KconfigDomain.BUSYBOX:
      return 'BusyBox'
    case KconfigDomain.UBOOT:
      return 'U-Boot'
    default:
      return 'Kconfig'
  }
}

/** domainPrefix is the prefix every symbol of a domain carries in a .config. */
export function domainPrefix(domain: KconfigDomain): string {
  switch (domain) {
    case KconfigDomain.LINUX:
      return 'CONFIG_'
    case KconfigDomain.BUILDROOT:
      return 'BR2_'
    default:
      return 'CONFIG_'
  }
}

/**
 * KconfigSymbols indexes one domain's symbols by name. Each entry is the
 * resolution's delta for that symbol when the resolution carries one, and the
 * catalog entry otherwise. The map is fresh per call; its entries are shared
 * with the messages passed in and must not be mutated.
 */
export type KconfigSymbols = ReadonlyMap<string, SymbolEntry>

/**
 * effectiveChange is a resolved symbol a person sees as changed: blocked,
 * its value differs from the baseline, or the resolution overrode what was
 * requested. A request that only restates the baseline, which a resolution
 * lists among its changed symbols by contract, is no change. The CLI's os
 * config diff uses the same test.
 */
export function effectiveChange(s: SymbolEntry): boolean {
  if (s.blocked) return true
  const effective = s.effectiveValue ?? ''
  if (effective !== (s.baselineValue ?? '')) return true
  const requested = s.requestedValue ?? ''
  return requested !== '' && requested !== effective
}

/**
 * indexSymbols overlays a resolution's symbol deltas on a catalog. Cost: one
 * pass over the catalog and one over the deltas, run once per catalog or
 * resolution change, never per keystroke.
 */
export function indexSymbols(
  catalog: DomainCatalog | undefined,
  resolution: DomainResolution | undefined,
): KconfigSymbols {
  const out = new Map<string, SymbolEntry>()
  for (const s of catalog?.symbols ?? []) {
    if (s.name) out.set(s.name, s)
  }
  for (const s of resolution?.symbolDeltas ?? []) {
    if (s.name) out.set(s.name, { ...out.get(s.name), ...s })
  }
  return out
}

/** SymbolMatch is a search hit and its rank; a lower rank sorts first. */
interface SymbolMatch {
  entry: SymbolEntry
  rank: number
}

// containsEvery reports whether text contains each word as a substring.
function containsEvery(text: string, words: string[]): boolean {
  return words.every((w) => text.includes(w))
}

/**
 * searchSymbols returns the symbols whose name or prompt contains every word
 * of the query, ranked: an exact name, a name that starts with the query, a
 * name that contains it, then a prompt match. The domain prefix is optional
 * in the query. limit caps the result. Cost: one pass over the symbols per
 * query, with no allocation for a symbol that misses.
 */
export function searchSymbols(
  symbols: KconfigSymbols,
  domain: KconfigDomain,
  query: string,
  limit: number,
): { matches: SymbolEntry[]; total: number } {
  // Normalize the query to upper-case words without the domain prefix.
  const prefix = domainPrefix(domain)
  const words = query
    .trim()
    .toUpperCase()
    .split(/\s+/)
    .filter(Boolean)
    .map((w) => (w.startsWith(prefix) ? w.slice(prefix.length) : w))
  if (words.length === 0) return { matches: [], total: 0 }
  const whole = words.join('_')

  // Rank every symbol that matches each word in its name or prompt.
  const hits: SymbolMatch[] = []
  for (const entry of symbols.values()) {
    const full = entry.name ?? ''
    const name = full.startsWith(prefix) ? full.slice(prefix.length) : full
    const prompt = (entry.prompt ?? '').toUpperCase()
    if (!containsEvery(`${name}\n${prompt}`, words)) continue
    const rank =
      name === whole
        ? 0
        : name.startsWith(whole)
          ? 1
          : name.includes(whole)
            ? 2
            : 3
    hits.push({ entry, rank })
  }

  // Sort by rank, then name, and keep the first limit hits.
  hits.sort(
    (a, b) =>
      a.rank - b.rank || (a.entry.name ?? '').localeCompare(b.entry.name ?? ''),
  )
  return {
    matches: hits.slice(0, limit).map((h) => h.entry),
    total: hits.length,
  }
}

/** editFor returns the draft's edit of one symbol, if any. */
export function editFor(
  edits: readonly KconfigEdit[],
  name: string,
): KconfigEdit | undefined {
  return edits.find((e) => e.symbolName === name)
}

/**
 * shownValue is the value a row shows: the person's pending edit, the
 * inherited baseline for a pending reset, or the resolved effective value.
 */
export function shownValue(
  entry: SymbolEntry,
  edit: KconfigEdit | undefined,
): string {
  if (edit?.reset ?? false) return entry.baselineValue ?? ''
  if (edit) return edit.value ?? ''
  return entry.effectiveValue ?? ''
}

/**
 * valueOptions lists the values a bool, tristate or choice symbol offers, in
 * display order. The Worker's allowedValues narrows them when it is set, so
 * a tristate whose dependencies only allow y and n never offers m.
 */
export function valueOptions(entry: SymbolEntry): string[] {
  const allowed = entry.allowedValues ?? []
  switch (entry.type) {
    case SymbolType.BOOL:
      return ['n', 'y'].filter(
        (v) => allowed.length === 0 || allowed.includes(v),
      )
    case SymbolType.TRISTATE:
      return ['n', 'm', 'y'].filter(
        (v) => allowed.length === 0 || allowed.includes(v),
      )
    case SymbolType.CHOICE:
      return [...allowed]
    default:
      return []
  }
}

/**
 * checkValue returns why a typed value is refused, or null when the Worker
 * may evaluate it. Only the value's form is checked here; whether Kconfig
 * accepts it is the Worker's answer.
 */
export function checkValue(entry: SymbolEntry, value: string): string | null {
  switch (entry.type) {
    case SymbolType.INT: {
      if (!/^-?\d+$/.test(value)) return 'Enter a whole number.'
      if (entry.hasRange ?? false) {
        const n = BigInt(value)
        const min = entry.rangeMin ?? 0n
        const max = entry.rangeMax ?? 0n
        if (n < min || n > max) return `Enter a number from ${min} to ${max}.`
      }
      return null
    }
    case SymbolType.HEX:
      return /^0x[0-9a-f]+$/i.test(value)
        ? null
        : 'Enter a hex number such as 0x1f.'
    default:
      return null
  }
}

/**
 * prerequisiteEdits returns the edits that set a blocked symbol to value
 * together with every unmet prerequisite at its required value, in the
 * prerequisites' order and then the symbol itself. The person sees and sends
 * this batch as one change, so no prerequisite changes silently.
 */
export function prerequisiteEdits(
  domain: KconfigDomain,
  entry: SymbolEntry,
  value: string,
): KconfigEdit[] {
  const edits: KconfigEdit[] = (entry.prerequisites ?? [])
    .filter((p) => !(p.satisfied ?? false) && p.symbolName)
    .map((p) => ({
      domain,
      symbolName: p.symbolName,
      value: p.requiredValue ?? 'y',
    }))
  edits.push({ domain, symbolName: entry.name, value })
  return edits
}

/** originLabel names where a value came from, in merge-order words. */
export function originLabel(origin: ValueOrigin | undefined): string {
  switch (origin) {
    case ValueOrigin.DEFAULT:
      return 'Kconfig default'
    case ValueOrigin.BASE_PRE:
      return 'SkiffOS base (pre)'
    case ValueOrigin.DEPENDENCY:
      return 'Dependency layer'
    case ValueOrigin.LAYER:
      return 'Layer'
    case ValueOrigin.REPO_OVERRIDE:
      return 'Repository override'
    case ValueOrigin.WORKSPACE_OVERRIDE:
      return 'Workspace override'
    case ValueOrigin.BASE_POST:
      return 'SkiffOS base (post)'
    case ValueOrigin.SELECTED:
      return 'Kconfig select'
    case ValueOrigin.IMPLIED:
      return 'Kconfig imply'
    default:
      return 'Unknown source'
  }
}

/**
 * setByLabel says what set a symbol's effective value: the layer that wrote
 * it, the symbol whose select pulled it in, or the Kconfig default.
 */
export function setByLabel(entry: SymbolEntry): string {
  const origin = entry.effectiveOrigin
  const label = originLabel(origin)
  if (origin === ValueOrigin.SELECTED || origin === ValueOrigin.IMPLIED) {
    const from = entry.selectedBy?.[0]
    return from ? `${label}, from ${from}` : label
  }
  if (origin === ValueOrigin.WORKSPACE_OVERRIDE) return `${label} (your change)`
  const layer = entry.effectiveSourceLayer
  return layer ? `${label} ${layer}` : label
}

/** assignmentPlace is a file and line of an assignment, as path:line. */
export function assignmentPlace(a: AssignmentRecord): string {
  const path = a.filePath ?? ''
  return a.lineNumber ? `${path}:${a.lineNumber}` : path
}

/** assignmentValue words an assignment's value as the fragment line writes it. */
export function assignmentValue(a: AssignmentRecord): string {
  return (a.explicitDisable ?? false) ? 'is not set' : (a.value ?? '')
}
