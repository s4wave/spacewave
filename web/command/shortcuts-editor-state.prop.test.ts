import * as fc from 'fast-check'
import { describe, expect, it } from 'vitest'
import {
  CommandFocusContext,
  CommandSurface,
  type CommandBinding,
} from '@s4wave/sdk/command/command.pb.js'

import {
  createEmptyKeybindingOverrideSet,
  setCommandBindingsOverride,
  setKeybindingCommandOverride,
  type KeybindingOverrideSet,
} from './keybinding-overrides.js'
import { resetAllEdit, type Keymap, type KeymapEdit } from './keymap-edit.js'
import {
  editorHint,
  initialShortcutsEditorState,
  retryWrite,
  saveEdit,
  saveWriteOnDevice,
  shortcutsEditorReducer,
  shownActions,
  type KeymapStores,
  type ShortcutAction,
  type ShortcutsEditorEvent,
  type ShortcutsEditorState,
} from './shortcuts-editor-state.js'

// Drives random sequences of ShortcutsEditor.tla's actions through the real
// reducer and save functions against in-memory keymaps, and asserts the
// spec's invariants after every step. The account keymap is a compare and
// swap, as the real one is: a write lands only if nobody changed the account
// since it was sent.

type Who = 'member' | 'cloud' | 'guest'

const CMD = 'notes.link'
const OTHER = 'shell.palette'

function combo(value: string): CommandBinding {
  return {
    id: `key-${value}`,
    surface: CommandSurface.WEB,
    when: CommandFocusContext.GLOBAL,
    binding: { case: 'combo', value: { combo: value } },
  }
}

const defaults: Record<string, CommandBinding[]> = {
  [CMD]: [combo('CmdOrCtrl+J')],
  [OTHER]: [combo('CmdOrCtrl+K')],
}
const free = combo('CmdOrCtrl+L')
const taken = combo('CmdOrCtrl+K')

type Step =
  | { kind: 'press'; action: ShortcutAction }
  | { kind: 'recordFree' }
  | { kind: 'recordTaken' }
  | { kind: 'writeLands' }
  | { kind: 'writeFails' }
  | { kind: 'changedElsewhere'; keys: boolean }

const actions: ShortcutAction[] = [
  'change',
  'remove',
  'reset',
  'resetAll',
  'deviceOnly',
  'cancel',
  'take',
  'keepBoth',
  'tryAnother',
  'retry',
  'saveOnDevice',
  'discard',
]

const stepArb: fc.Arbitrary<Step> = fc.oneof(
  {
    weight: 6,
    arbitrary: fc
      .constantFrom(...actions)
      .map((action) => ({ kind: 'press' as const, action })),
  },
  { weight: 2, arbitrary: fc.constant({ kind: 'recordFree' as const }) },
  { weight: 2, arbitrary: fc.constant({ kind: 'recordTaken' as const }) },
  { weight: 2, arbitrary: fc.constant({ kind: 'writeLands' as const }) },
  { weight: 1, arbitrary: fc.constant({ kind: 'writeFails' as const }) },
  {
    weight: 1,
    arbitrary: fc
      .boolean()
      .map((keys) => ({ kind: 'changedElsewhere' as const, keys })),
  },
)

// settle lets a resolved or rejected account write reach the reducer.
async function settle(): Promise<void> {
  for (let i = 0; i < 4; i++) await Promise.resolve()
}

class Harness {
  state: ShortcutsEditorState = initialShortcutsEditorState()
  keymap: Keymap
  accountWrites = 0
  private accountVersion = 0
  private inFlight: {
    next: KeybindingOverrideSet
    version: number
    resolve: () => void
    reject: (error: Error) => void
  } | null = null
  readonly stores: KeymapStores

  constructor(
    readonly who: Who,
    accountHoldsKeys: boolean,
  ) {
    let account = createEmptyKeybindingOverrideSet()
    if (accountHoldsKeys && who !== 'guest') {
      account = setCommandBindingsOverride(account, CMD, [combo('CmdOrCtrl+U')])
    }
    this.keymap = { account, device: createEmptyKeybindingOverrideSet() }
    this.stores = {
      accountWritable: who === 'member',
      read: () => this.keymap,
      writeDevice: (next) => {
        this.keymap = { ...this.keymap, device: next }
      },
      writeAccount: (next) => {
        this.accountWrites++
        return new Promise<void>((resolve, reject) => {
          this.inFlight = {
            next,
            version: this.accountVersion,
            resolve,
            reject,
          }
        })
      },
      defaults: (commandId) => defaults[commandId] ?? [],
    }
  }

  get writable(): boolean {
    return this.who === 'member'
  }

  dispatch = (event: ShortcutsEditorEvent): void => {
    this.state = shortcutsEditorReducer(this.state, event)
  }

  keysOf(commandId: string): CommandBinding[] {
    const override =
      this.keymap.device.overrides[commandId] ??
      this.keymap.account.overrides[commandId]
    return override ? (override.bindings ?? []) : defaults[commandId]
  }

  facts() {
    const src = this.keymap.device.overrides[CMD]
      ? 'device'
      : this.keymap.account.overrides[CMD]
        ? 'account'
        : 'default'
    return {
      src,
      has: this.keysOf(CMD).length > 0,
      canReset: src === 'device' || (src === 'account' && this.writable),
    }
  }

  shown(): ReadonlySet<ShortcutAction> {
    return shownActions(this.state, this.facts(), this.writable)
  }

  save(edit: KeymapEdit): void {
    saveEdit(this.stores, this.state, this.dispatch, edit)
  }

  press(action: ShortcutAction): void {
    switch (action) {
      case 'change':
        return this.dispatch({
          type: 'record',
          target: { kind: 'command', commandId: CMD, slot: 0, sequence: false },
        })
      case 'cancel':
        return this.dispatch({ type: 'cancel' })
      case 'tryAnother':
        return this.dispatch({ type: 'tryAnother' })
      case 'deviceOnly':
        return this.dispatch({
          type: 'deviceOnly',
          deviceOnly: !this.state.deviceOnly,
        })
      case 'remove':
        return this.save({ kind: 'remove', bindings: { [CMD]: [] } })
      case 'reset':
        return this.save({ kind: 'reset', bindings: { [CMD]: null } })
      case 'resetAll':
        return this.save(resetAllEdit(this.keymap))
      case 'take':
        return this.save({
          kind: 'take',
          bindings: { [CMD]: [taken], [OTHER]: [] },
        })
      case 'keepBoth':
        return this.save({
          kind: 'both',
          bindings: { [CMD]: [taken], [OTHER]: this.keysOf(OTHER) },
        })
      case 'retry':
        return retryWrite(this.stores, this.state, this.dispatch)
      case 'saveOnDevice':
        return saveWriteOnDevice(this.stores, this.state, this.dispatch)
      case 'discard':
        return this.dispatch({ type: 'settled' })
    }
  }

  async run(step: Step): Promise<void> {
    switch (step.kind) {
      case 'press':
        // A control that is not on screen cannot be pressed.
        if (this.shown().has(step.action)) this.press(step.action)
        return
      case 'recordFree':
        if (this.state.mode.kind !== 'recording') return
        return this.save({ kind: 'set', bindings: { [CMD]: [free] } })
      case 'recordTaken':
        return this.dispatch({
          type: 'contested',
          binding: taken,
          contested: [
            {
              commandId: OTHER,
              label: 'Command Palette',
              current: this.keysOf(OTHER),
              remaining: [],
            },
          ],
        })
      case 'writeLands': {
        const write = this.inFlight
        if (!write) return
        this.inFlight = null
        if (write.version !== this.accountVersion) {
          write.reject(new Error('Your shortcuts changed on another device.'))
        } else {
          this.keymap = { ...this.keymap, account: write.next }
          this.accountVersion++
          write.resolve()
        }
        return settle()
      }
      case 'writeFails': {
        const write = this.inFlight
        if (!write) return
        this.inFlight = null
        write.reject(new Error('You are offline.'))
        return settle()
      }
      case 'changedElsewhere': {
        if (this.who === 'guest') return
        this.accountVersion++
        this.keymap = {
          ...this.keymap,
          account: step.keys
            ? setCommandBindingsOverride(this.keymap.account, CMD, [
                combo('CmdOrCtrl+Y'),
              ])
            : setKeybindingCommandOverride(this.keymap.account, CMD, null),
        }
        return
      }
    }
  }

  snapshot(): string {
    return JSON.stringify([this.state, this.keymap, this.accountWrites])
  }
}

interface Scenario {
  who: Who
  accountHoldsKeys: boolean
  steps: Step[]
}

const scenarioArb: fc.Arbitrary<Scenario> = fc.record({
  who: fc.constantFrom<Who>('member', 'cloud', 'guest'),
  accountHoldsKeys: fc.boolean(),
  steps: fc.array(stepArb, { maxLength: 40 }),
})

// forEachStep runs a scenario and calls check after every step.
async function forEachStep(
  scenario: Scenario,
  check: (harness: Harness, step: Step, before: string) => void,
): Promise<void> {
  const harness = new Harness(scenario.who, scenario.accountHoldsKeys)
  for (const step of scenario.steps) {
    const shownBefore = harness.shown()
    const before = harness.snapshot()
    await harness.run(step)
    check(
      harness,
      step.kind === 'press' && !shownBefore.has(step.action)
        ? { kind: 'recordTaken' }
        : step,
      before,
    )
  }
}

describe('shortcuts editor state follows ShortcutsEditor.tla', () => {
  it('EveryShownActionWorks: a control on screen is one the stores accept, and pressing it does something', async () => {
    await fc.assert(
      fc.asyncProperty(scenarioArb, async (scenario) => {
        const harness = new Harness(scenario.who, scenario.accountHoldsKeys)
        for (const step of scenario.steps) {
          const shown = harness.shown()
          const facts = harness.facts()
          if (shown.has('reset') || shown.has('resetAll')) {
            expect(facts.canReset).toBe(true)
          }
          if (shown.has('retry') || shown.has('deviceOnly')) {
            expect(harness.writable).toBe(true)
          }
          const before = harness.snapshot()
          await harness.run(step)
          if (step.kind === 'press' && shown.has(step.action)) {
            expect(harness.snapshot()).not.toBe(before)
          }
        }
      }),
      { numRuns: 500 },
    )
  })

  it('NobodyIsStuck: a person with nothing to press is told why', async () => {
    await fc.assert(
      fc.asyncProperty(scenarioArb, (scenario) =>
        forEachStep(scenario, (harness) => {
          if (harness.shown().size === 0) {
            expect(editorHint(harness.state)).not.toBe('')
          }
        }),
      ),
      { numRuns: 300 },
    )
  })

  it('OnlyWritableAccountsWait: nobody waits on an account they cannot write', async () => {
    await fc.assert(
      fc.asyncProperty(scenarioArb, (scenario) =>
        forEachStep(scenario, (harness) => {
          if (!harness.writable) {
            expect(harness.state.write.kind).toBe('idle')
            expect(harness.accountWrites).toBe(0)
          }
        }),
      ),
      { numRuns: 300 },
    )
  })

  it('RecorderCanBeLeft: recording and the conflict question always offer Cancel', async () => {
    await fc.assert(
      fc.asyncProperty(scenarioArb, (scenario) =>
        forEachStep(scenario, (harness) => {
          const { mode, write } = harness.state
          if (mode.kind !== 'list' && write.kind === 'idle') {
            expect(harness.shown().has('cancel')).toBe(true)
          }
          // No edit is taken while the account write is out.
          if (write.kind !== 'idle') expect(mode.kind).toBe('list')
        }),
      ),
      { numRuns: 300 },
    )
  })

  it('writes whole commands only, and an account save leaves no device exception hiding it', async () => {
    await fc.assert(
      fc.asyncProperty(scenarioArb, (scenario) =>
        forEachStep(scenario, (harness, step, before) => {
          for (const store of [harness.keymap.account, harness.keymap.device]) {
            for (const override of Object.values(store.overrides)) {
              expect(override.replaceBindings).toBe(true)
              expect(override.disabled ?? false).toBe(false)
              expect(override.clearedBindingIds ?? []).toEqual([])
            }
          }
          // NoKeyNoClaim and DefaultHasKeys: a command on its default has
          // keys.
          if (harness.facts().src === 'default') {
            expect(harness.facts().has).toBe(true)
          }
          const was = JSON.parse(before) as [ShortcutsEditorState, Keymap]
          const landed =
            step.kind === 'writeLands' &&
            was[0].write.kind === 'pending' &&
            harness.state.write.kind === 'idle'
          if (landed && was[0].write.kind === 'pending') {
            const { edit, target } = was[0].write
            for (const [commandId, bindings] of Object.entries(edit.bindings)) {
              if (target === 'account' || bindings === null) {
                expect(
                  harness.keymap.device.overrides[commandId],
                ).toBeUndefined()
              }
            }
          }
        }),
      ),
      { numRuns: 300 },
    )
  })

  it('a failed write changes nothing until the person decides, and each choice ends it', async () => {
    const harness = new Harness('member', false)
    harness.press('change')
    await harness.run({ kind: 'recordFree' })
    expect(harness.state.write.kind).toBe('pending')
    expect(harness.keysOf(CMD)).toEqual(defaults[CMD])

    await harness.run({ kind: 'writeFails' })
    expect(harness.state.write).toMatchObject({
      kind: 'failed',
      reason: 'You are offline.',
    })
    expect(harness.keysOf(CMD)).toEqual(defaults[CMD])
    expect([...harness.shown()].sort()).toEqual([
      'discard',
      'retry',
      'saveOnDevice',
    ])

    harness.press('saveOnDevice')
    expect(harness.state.write.kind).toBe('idle')
    expect(harness.keysOf(CMD)).toEqual([free])
    expect(harness.keymap.account.overrides[CMD]).toBeUndefined()
  })

  it('keeping a failed reset on this device writes the default keys out as the exception', async () => {
    const harness = new Harness('member', true)
    harness.press('reset')
    await harness.run({ kind: 'writeFails' })
    harness.press('saveOnDevice')

    expect(harness.keymap.account.overrides[CMD]).toBeDefined()
    expect(
      harness.keysOf(CMD).map((binding) => binding.binding?.value),
    ).toEqual(defaults[CMD].map((binding) => binding.binding?.value))
  })
})
