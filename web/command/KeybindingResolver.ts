import {
  CommandFocusContext,
  type Command,
  CommandSurface,
  type CommandBinding,
} from '@s4wave/sdk/command/command.pb.js'
import type { CommandState } from '@s4wave/sdk/command/registry/registry.pb.js'
import {
  detectPlatform,
  formatKeySteps,
  normalizeKeyCombo,
  type KeybindingPlatform,
} from './key-combo.js'
import {
  defaultKeybindingSettings,
  resolveKeybindingSettings,
  type KeybindingOverrideLayer,
  type KeybindingOverrideScope,
} from './keybinding-overrides.js'

export {
  comboFromKeyboardEvent,
  normalizeKeyCombo,
  type KeybindingPlatform,
} from './key-combo.js'

export type ResolvedBindingKind = 'combo' | 'sequence'

export interface KeybindingResolverOptions {
  platform?: KeybindingPlatform
  surface: import('@s4wave/sdk/command/command.pb.js').CommandSurface
  leaderCombo?: string
  // overrideLayers are the person's keymaps, weakest first. A later layer
  // replaces an earlier one's keys for a command and outranks it on a key.
  overrideLayers?: KeybindingOverrideLayer[]
  // includeInactive also resolves commands that are registered but not
  // active or enabled right now. The dispatcher leaves it off; the shortcuts
  // editor turns it on so every command can be found and rebound.
  includeInactive?: boolean
}

export interface SelectedKeybindingMatch {
  binding?: ResolvedCommandBinding
  conflict?: KeybindingConflict
}

export interface ResolvedCommandBinding {
  commandId: string
  label: string
  bindingId: string
  kind: ResolvedBindingKind
  context: CommandFocusContext
  combo?: string
  sequence?: string[]
  // steps is the shortcut as stored, one entry per step, with the Leader
  // step replaced by the leader key. It is the form the screen draws.
  steps: string[]
  // display is steps written as text for this platform.
  display: string
  command: Command
  source: CommandBinding
  sourceLayer: KeybindingOverrideScope | 'default'
  sourceLayerLabel: string
  // rank orders who wins a key: 0 for a built-in default, then one more for
  // each of the person's layers. On one key in one place the single highest
  // rank answers. A tie at the top is a conflict.
  rank: number
  // shadowedBy is the command that outranks this binding on its key. A
  // shadowed binding never runs and is left off menus and hints.
  shadowedBy?: string
}

export interface KeybindingConflict {
  context: CommandFocusContext
  kind: ResolvedBindingKind
  key: string
  bindings: ResolvedCommandBinding[]
}

export interface KeybindingSequenceNode {
  step?: string
  children: Map<string, KeybindingSequenceNode>
  bindings: ResolvedCommandBinding[]
  conflicts: KeybindingConflict[]
}

export interface KeybindingGraph {
  bindingsByCommandId: Map<string, ResolvedCommandBinding[]>
  comboBindings: Map<string, ResolvedCommandBinding>
  comboConflicts: Map<string, KeybindingConflict>
  sequenceTrie: KeybindingSequenceNode
  conflicts: KeybindingConflict[]
  leaderCombo: string
  whichKeyDelayMs: number
  platform: KeybindingPlatform
}

export function resolveKeybindings(
  commands: CommandState[],
  opts: KeybindingResolverOptions,
): KeybindingGraph {
  if (
    opts.surface !== CommandSurface.WEB &&
    opts.surface !== CommandSurface.TUI
  )
    throw new Error('keybinding resolver requires WEB or TUI surface')
  const platform = opts.platform ?? detectPlatform()
  const overrideLayers = opts.overrideLayers ?? []
  const settings = resolveKeybindingSettings(overrideLayers, {
    ...defaultKeybindingSettings,
    leaderCombo: opts.leaderCombo ?? defaultKeybindingSettings.leaderCombo,
  })
  const leaderCombo = settings.leaderCombo
  const bindings = collectBindings(
    commands,
    platform,
    leaderCombo,
    overrideLayers,
    opts.surface,
    opts.includeInactive ?? false,
  )
  const bindingsByCommandId = groupBindingsByCommandId(bindings)
  const comboBuckets = bucketBindings(
    bindings.filter((binding) => binding.kind === 'combo'),
    (binding) => binding.combo ?? '',
  )
  const sequenceBuckets = bucketBindings(
    bindings.filter((binding) => binding.kind === 'sequence'),
    (binding) => (binding.sequence ?? []).join(' '),
  )
  const comboConflicts = new Map<string, KeybindingConflict>()
  const comboBindings = new Map<string, ResolvedCommandBinding>()
  const conflicts: KeybindingConflict[] = []

  for (const [key, bucket] of comboBuckets) {
    const winners = settleBucket(bucket)
    if (winners.length > 1) {
      const conflict = buildConflict(winners, 'combo', key)
      comboConflicts.set(key, conflict)
      conflicts.push(conflict)
      continue
    }
    comboBindings.set(key, winners[0])
  }

  const sequenceTrie = createSequenceNode()
  for (const [key, bucket] of sequenceBuckets) {
    const winners = settleBucket(bucket)
    if (winners.length > 1) {
      const conflict = buildConflict(winners, 'sequence', key)
      conflicts.push(conflict)
      insertSequence(sequenceTrie, winners[0].sequence ?? [], [], conflict)
      continue
    }
    insertSequence(sequenceTrie, winners[0].sequence ?? [], winners, undefined)
  }

  return {
    bindingsByCommandId,
    comboBindings,
    comboConflicts,
    sequenceTrie,
    conflicts,
    leaderCombo,
    whichKeyDelayMs: settings.whichKeyDelayMs,
    platform,
  }
}

// settleBucket decides who answers one key in one place. The bindings with
// the highest rank win and every other binding is marked shadowed. One
// winner runs. Several winners from different commands are a conflict: the
// person chooses when the key is pressed, and nothing is picked for them.
function settleBucket(
  bucket: ResolvedCommandBinding[],
): ResolvedCommandBinding[] {
  let top = 0
  for (const binding of bucket) top = Math.max(top, binding.rank)
  const winners: ResolvedCommandBinding[] = []
  const seen = new Set<string>()
  for (const binding of bucket) {
    if (binding.rank !== top || seen.has(binding.commandId)) continue
    seen.add(binding.commandId)
    winners.push(binding)
  }
  for (const binding of bucket) {
    if (binding.rank < top) binding.shadowedBy = winners[0].commandId
  }
  return winners
}

export function createSequenceNode(step?: string): KeybindingSequenceNode {
  return {
    step,
    children: new Map(),
    bindings: [],
    conflicts: [],
  }
}

export function contextKey(context: CommandFocusContext, key: string): string {
  return `${context}:${key}`
}

// getCommandDisplayBindings returns the shortcuts that run a command, written
// as text for this platform. A shortcut that means another command elsewhere
// is followed by the place it works in.
export function getCommandDisplayBindings(
  graph: KeybindingGraph,
  commandId: string,
  kind?: ResolvedBindingKind,
): string[] {
  const allBindings = liveBindings(graph, kind)
  return (graph.bindingsByCommandId.get(commandId) ?? [])
    .filter(
      (binding) => !binding.shadowedBy && (!kind || binding.kind === kind),
    )
    .map((binding) => displayWithContext(binding, allBindings))
}

// getCommandMenuBinding returns one canonical combo binding for a menu row:
// the person's own key when they set one, else the default.
export function getCommandMenuBinding(
  graph: KeybindingGraph,
  commandId: string,
): string | undefined {
  let binding: ResolvedCommandBinding | undefined
  for (const candidate of graph.bindingsByCommandId.get(commandId) ?? []) {
    if (candidate.kind !== 'combo' || candidate.shadowedBy) continue
    if (!binding || candidate.rank >= binding.rank) binding = candidate
  }
  if (!binding) return undefined
  return displayWithContext(binding, liveBindings(graph, 'combo'))
}

function liveBindings(
  graph: KeybindingGraph,
  kind?: ResolvedBindingKind,
): ResolvedCommandBinding[] {
  return [...graph.bindingsByCommandId.values()]
    .flat()
    .filter(
      (binding) => !binding.shadowedBy && (!kind || binding.kind === kind),
    )
}

function displayWithContext(
  binding: ResolvedCommandBinding,
  allBindings: ResolvedCommandBinding[],
): string {
  return bindingNeedsContextLabel(binding, allBindings)
    ? `${binding.display} ${focusContextPlace(binding.context).toLowerCase()}`
    : binding.display
}

// focusContextPlace says where a shortcut works, as a person would.
export function focusContextPlace(context: CommandFocusContext): string {
  switch (context) {
    case CommandFocusContext.SHELL_TAB:
      return 'In a tab'
    case CommandFocusContext.EDITOR:
      return 'In an editor'
    case CommandFocusContext.LIST:
      return 'In a list'
    case CommandFocusContext.TREE:
      return 'In a tree'
    case CommandFocusContext.CANVAS:
      return 'On a canvas'
    case CommandFocusContext.MODAL:
      return 'In a dialog'
    case CommandFocusContext.TEXT_INPUT:
      return 'While typing'
    default:
      return 'Anywhere'
  }
}

export function selectActiveComboMatch(
  graph: KeybindingGraph,
  activeFocusContexts: readonly CommandFocusContext[],
  combo: string,
): SelectedKeybindingMatch | undefined {
  for (const context of reverseContexts(
    activeBindingContexts(activeFocusContexts),
  )) {
    const key = contextKey(context, combo)
    const conflict = graph.comboConflicts.get(key)
    if (conflict) return { conflict }
    const binding = graph.comboBindings.get(key)
    if (binding) return { binding }
  }
  return undefined
}

/**
 * listActiveBindings returns the shortcuts that would run for a focus, with
 * the most specific place first. A key a more specific place already answers
 * is left out of the wider places, as the dispatcher would never reach it.
 */
export function listActiveBindings(
  graph: KeybindingGraph,
  activeFocusContexts: readonly CommandFocusContext[],
): ResolvedCommandBinding[] {
  const all = [...graph.bindingsByCommandId.values()].flat()
  const claimed = new Set<string>()
  const active: ResolvedCommandBinding[] = []
  for (const context of reverseContexts(
    activeBindingContexts(activeFocusContexts),
  )) {
    const keys: string[] = []
    for (const binding of all) {
      if (binding.context !== context || binding.shadowedBy) continue
      const key = `${binding.kind}:${binding.combo ?? (binding.sequence ?? []).join(' ')}`
      if (claimed.has(key)) continue
      keys.push(key)
      active.push(binding)
    }
    for (const key of keys) claimed.add(key)
  }
  return active
}

export function selectActiveSequenceNode(
  node: KeybindingSequenceNode,
  activeFocusContexts: readonly CommandFocusContext[],
): KeybindingSequenceNode | undefined {
  return selectSequenceNode(node, activeBindingContexts(activeFocusContexts))
}

interface LayeredCommandBinding {
  binding: CommandBinding
  sourceLayer: KeybindingOverrideScope | 'default'
  sourceLayerLabel: string
  rank: number
}

function collectBindings(
  commands: CommandState[],
  platform: KeybindingPlatform,
  leaderCombo: string,
  overrideLayers: KeybindingOverrideLayer[],
  surface: import('@s4wave/sdk/command/command.pb.js').CommandSurface,
  includeInactive: boolean,
): ResolvedCommandBinding[] {
  const bindings: ResolvedCommandBinding[] = []
  const leaderStep = normalizeKeyCombo(leaderCombo, platform)

  for (const state of commands) {
    const command = state.command
    const commandId = command?.commandId
    if (!command || !commandId) continue
    if (!includeInactive && (!state.active || state.enabled === false)) {
      continue
    }

    for (const layeredBinding of commandEffectiveBindings(
      command,
      commandId,
      overrideLayers,
    )) {
      const resolved = resolveCommandBinding(
        command,
        commandId,
        layeredBinding,
        platform,
        leaderStep,
        leaderCombo,
      )
      if (resolved && resolved.source.surface === surface)
        bindings.push(resolved)
    }
  }

  return bindings
}

function commandDefaultBindings(command: Command): CommandBinding[] {
  return command.defaultBindings ?? []
}

function commandEffectiveBindings(
  command: Command,
  commandId: string,
  overrideLayers: KeybindingOverrideLayer[],
): LayeredCommandBinding[] {
  let bindings: LayeredCommandBinding[] = commandDefaultBindings(command).map(
    (binding) => ({
      binding,
      sourceLayer: 'default',
      sourceLayerLabel: 'Default',
      rank: 0,
    }),
  )

  for (const [index, layer] of overrideLayers.entries()) {
    const override = layer.overrideSet.overrides[commandId]
    if (!override) continue
    if (override.disabled) {
      bindings = []
      continue
    }
    if (override.replaceBindings) bindings = []
    if (override.clearedBindingIds?.length) {
      const cleared = new Set(override.clearedBindingIds)
      bindings = bindings.filter(
        (binding) =>
          !cleared.has(binding.binding.id || defaultBindingId(binding.binding)),
      )
    }
    bindings.push(
      ...(override.bindings ?? []).map((binding) => ({
        binding,
        sourceLayer: layer.scope,
        sourceLayerLabel: layer.label,
        rank: index + 1,
      })),
    )
  }

  return bindings
}

function resolveCommandBinding(
  command: Command,
  commandId: string,
  layeredBinding: LayeredCommandBinding,
  platform: KeybindingPlatform,
  leaderStep: string,
  leaderCombo: string,
): ResolvedCommandBinding | null {
  const binding = layeredBinding.binding
  const context =
    binding.when == null || binding.when === CommandFocusContext.UNSPECIFIED
      ? CommandFocusContext.GLOBAL
      : binding.when
  const bindingId = binding.id || defaultBindingId(binding)
  if (binding.binding?.case === 'sequence') {
    const sourceSequence = binding.binding.value.steps ?? []
    const sequence = sourceSequence.flatMap((step) => {
      const normalized =
        step === 'Leader' ? leaderStep : normalizeKeyCombo(step, platform)
      return normalized ? [normalized] : []
    })
    if (!sequence.length) return null
    const steps = sourceSequence.map((step) =>
      step === 'Leader' ? leaderCombo : step,
    )
    return {
      commandId,
      label: command.label ?? commandId,
      bindingId,
      kind: 'sequence',
      context,
      sequence,
      steps,
      display: formatKeySteps(steps, platform),
      command,
      source: binding,
      sourceLayer: layeredBinding.sourceLayer,
      sourceLayerLabel: layeredBinding.sourceLayerLabel,
      rank: layeredBinding.rank,
    }
  }

  if (binding.binding?.case !== 'combo') return null
  const comboText = binding.binding.value.combo
  if (!comboText) return null
  const combo = normalizeKeyCombo(comboText, platform)
  if (!combo) return null
  return {
    commandId,
    label: command.label ?? commandId,
    bindingId,
    kind: 'combo',
    context,
    combo,
    steps: [comboText],
    display: formatKeySteps([comboText], platform),
    command,
    source: binding,
    sourceLayer: layeredBinding.sourceLayer,
    sourceLayerLabel: layeredBinding.sourceLayerLabel,
    rank: layeredBinding.rank,
  }
}

function defaultBindingId(binding: CommandBinding): string {
  if (binding.binding?.case === 'sequence') return 'default-sequence'
  return 'default-combo'
}

function activeBindingContexts(
  activeFocusContexts: readonly CommandFocusContext[],
): CommandFocusContext[] {
  const normalizedContexts = normalizeActiveFocusContexts(activeFocusContexts)
  if (
    !normalizedContexts.includes(CommandFocusContext.EDITOR) &&
    !normalizedContexts.includes(CommandFocusContext.TEXT_INPUT)
  ) {
    return normalizedContexts
  }
  return normalizedContexts.filter(
    (context) =>
      context === CommandFocusContext.EDITOR ||
      context === CommandFocusContext.TEXT_INPUT,
  )
}

function normalizeActiveFocusContexts(
  activeFocusContexts: readonly CommandFocusContext[],
): CommandFocusContext[] {
  const normalized: CommandFocusContext[] = []
  const seen = new Set<CommandFocusContext>()
  for (const context of [CommandFocusContext.GLOBAL, ...activeFocusContexts]) {
    if (context === CommandFocusContext.UNSPECIFIED || seen.has(context)) {
      continue
    }
    seen.add(context)
    normalized.push(context)
  }
  return normalized
}

function reverseContexts(
  contexts: readonly CommandFocusContext[],
): CommandFocusContext[] {
  return [...contexts].reverse()
}

function selectSequenceNode(
  node: KeybindingSequenceNode,
  activeContexts: readonly CommandFocusContext[],
): KeybindingSequenceNode | undefined {
  const children = new Map<string, KeybindingSequenceNode>()
  for (const [step, child] of node.children) {
    const selectedChild = selectSequenceNode(child, activeContexts)
    if (selectedChild) children.set(step, selectedChild)
  }

  const terminal = selectSequenceTerminal(node, activeContexts)
  const bindings = terminal?.binding ? [terminal.binding] : []
  const conflicts = terminal?.conflict ? [terminal.conflict] : []
  if (!children.size && !bindings.length && !conflicts.length) return undefined

  return {
    step: node.step,
    children,
    bindings,
    conflicts,
  }
}

function selectSequenceTerminal(
  node: KeybindingSequenceNode,
  activeContexts: readonly CommandFocusContext[],
): SelectedKeybindingMatch | undefined {
  const conflictsByContext = new Map(
    node.conflicts.map((candidate) => [candidate.context, candidate]),
  )
  const bindingsByContext = new Map(
    node.bindings.map((candidate) => [candidate.context, candidate]),
  )
  for (const context of reverseContexts(activeContexts)) {
    const conflict = conflictsByContext.get(context)
    if (conflict) return { conflict }
    const binding = bindingsByContext.get(context)
    if (binding) return { binding }
  }
  return undefined
}

function bindingNeedsContextLabel(
  binding: ResolvedCommandBinding,
  bindings: ResolvedCommandBinding[],
): boolean {
  const key = bindingMatchKey(binding)
  for (const other of bindings) {
    if (other === binding) continue
    if (other.context === binding.context) continue
    if (bindingMatchKey(other) === key) return true
  }
  return false
}

function bindingMatchKey(binding: ResolvedCommandBinding): string {
  if (binding.kind === 'sequence') {
    return `${binding.kind}:${(binding.sequence ?? []).join(' ')}`
  }
  return `${binding.kind}:${binding.combo ?? ''}`
}

function groupBindingsByCommandId(
  bindings: ResolvedCommandBinding[],
): Map<string, ResolvedCommandBinding[]> {
  const grouped = new Map<string, ResolvedCommandBinding[]>()
  for (const binding of bindings) {
    let list = grouped.get(binding.commandId)
    if (!list) {
      list = []
      grouped.set(binding.commandId, list)
    }
    list.push(binding)
  }
  return grouped
}

function bucketBindings(
  bindings: ResolvedCommandBinding[],
  getKey: (binding: ResolvedCommandBinding) => string,
): Map<string, ResolvedCommandBinding[]> {
  const buckets = new Map<string, ResolvedCommandBinding[]>()
  for (const binding of bindings) {
    const key = contextKey(binding.context, getKey(binding))
    let bucket = buckets.get(key)
    if (!bucket) {
      bucket = []
      buckets.set(key, bucket)
    }
    bucket.push(binding)
  }
  return buckets
}

function buildConflict(
  bindings: ResolvedCommandBinding[],
  kind: ResolvedBindingKind,
  key: string,
): KeybindingConflict {
  return {
    context: bindings[0].context,
    kind,
    key: key.split(':').slice(1).join(':'),
    bindings,
  }
}

function insertSequence(
  root: KeybindingSequenceNode,
  sequence: string[],
  bindings: ResolvedCommandBinding[],
  conflict: KeybindingConflict | undefined,
): void {
  if (!sequence.length) return
  let node = root
  for (const step of sequence) {
    let child = node.children.get(step)
    if (!child) {
      child = createSequenceNode(step)
      node.children.set(step, child)
    }
    node = child
  }
  if (conflict) {
    node.conflicts.push(conflict)
    return
  }
  node.bindings.push(...bindings)
}
