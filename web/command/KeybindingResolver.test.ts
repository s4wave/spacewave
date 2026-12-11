import { describe, expect, it } from 'vitest'
import {
  CommandFocusContext,
  CommandSurface,
  type Command,
  type CommandBinding,
} from '@s4wave/sdk/command/command.pb.js'
import type { CommandState } from '@s4wave/sdk/command/registry/registry.pb.js'

import {
  contextKey,
  getCommandDisplayBindings,
  getCommandMenuBinding,
  listActiveBindings,
  normalizeKeyCombo,
  resolveKeybindings,
  selectActiveComboMatch,
  selectActiveSequenceNode,
} from './KeybindingResolver.js'
import type { KeybindingOverrideLayer } from './keybinding-overrides.js'

function commandState(
  command: Command,
  state: Pick<CommandState, 'active' | 'enabled'> = {},
): CommandState {
  return {
    active: state.active ?? true,
    enabled: state.enabled ?? true,
    command,
  }
}

function command(
  commandId: string,
  overrides: Omit<Command, 'commandId' | 'label'> = {},
): Command {
  return {
    commandId,
    label: commandId,
    ...overrides,
  }
}

function comboBinding(
  id: string,
  combo: string,
  when = CommandFocusContext.GLOBAL,
): CommandBinding {
  return {
    id,
    binding: { case: 'combo', value: { combo } },
    when,
    surface: CommandSurface.WEB,
  }
}

function sequenceBinding(
  id: string,
  steps: string[],
  when = CommandFocusContext.GLOBAL,
): CommandBinding {
  return {
    id,
    binding: { case: 'sequence', value: { steps } },
    when,
    surface: CommandSurface.WEB,
  }
}

describe('KeybindingResolver', () => {
  it('uses typed default bindings', () => {
    const graph = resolveKeybindings(
      [
        commandState(
          command('spacewave.precedence.open', {
            defaultBindings: [
              comboBinding('typed-open', 'Alt+O', CommandFocusContext.EDITOR),
            ],
          }),
        ),
      ],
      { surface: CommandSurface.WEB, platform: 'mac' },
    )

    const bindings = graph.bindingsByCommandId.get('spacewave.precedence.open')

    expect(
      bindings?.map((binding) => ({
        bindingId: binding.bindingId,
        combo: binding.combo,
        context: binding.context,
        display: binding.display,
      })),
    ).toEqual([
      {
        bindingId: 'typed-open',
        combo: 'alt+o',
        context: CommandFocusContext.EDITOR,
        display: '⌥O',
      },
    ])
    expect(
      graph.comboBindings.has(contextKey(CommandFocusContext.GLOBAL, 'meta+k')),
    ).toBe(false)
    expect(
      graph.comboBindings.get(contextKey(CommandFocusContext.EDITOR, 'alt+o')),
    ).toBe(bindings?.[0])
  })

  it('expands CmdOrCtrl according to the resolver platform option', () => {
    const commands = [
      commandState(
        command('spacewave.palette.toggle', {
          defaultBindings: [comboBinding('palette', 'CmdOrCtrl+Shift+P')],
        }),
      ),
    ]

    const macGraph = resolveKeybindings(commands, {
      surface: CommandSurface.WEB,
      platform: 'mac',
    })
    const otherGraph = resolveKeybindings(commands, {
      surface: CommandSurface.WEB,
      platform: 'other',
    })

    expect(
      macGraph.comboBindings.get(
        contextKey(CommandFocusContext.GLOBAL, 'meta+shift+p'),
      )?.commandId,
    ).toBe('spacewave.palette.toggle')
    expect(
      otherGraph.comboBindings.get(
        contextKey(CommandFocusContext.GLOBAL, 'ctrl+shift+p'),
      )?.commandId,
    ).toBe('spacewave.palette.toggle')
    expect(normalizeKeyCombo('CmdOrCtrl+Shift+P', 'mac')).toBe('meta+shift+p')
    expect(normalizeKeyCombo('CmdOrCtrl+Shift+P', 'other')).toBe('ctrl+shift+p')
  })

  it('filters inactive and disabled commands out of the resolved graph', () => {
    const graph = resolveKeybindings(
      [
        commandState(
          command('spacewave.active', {
            defaultBindings: [comboBinding('active', 'Ctrl+A')],
          }),
        ),
        commandState(
          command('spacewave.inactive', {
            defaultBindings: [comboBinding('inactive', 'Ctrl+I')],
          }),
          { active: false },
        ),
        commandState(
          command('spacewave.disabled', {
            defaultBindings: [comboBinding('disabled', 'Ctrl+D')],
          }),
          { enabled: false },
        ),
      ],
      { surface: CommandSurface.WEB, platform: 'other' },
    )

    expect([...graph.bindingsByCommandId.keys()]).toEqual(['spacewave.active'])
    expect([...graph.comboBindings.keys()]).toEqual([
      contextKey(CommandFocusContext.GLOBAL, 'ctrl+a'),
    ])
    expect(graph.conflicts).toEqual([])
  })

  it('records duplicate same-context combos as conflicts without overwriting combo dispatch', () => {
    const graph = resolveKeybindings(
      [
        commandState(
          command('spacewave.first', {
            defaultBindings: [
              comboBinding(
                'first-editor',
                'Ctrl+K',
                CommandFocusContext.EDITOR,
              ),
            ],
          }),
        ),
        commandState(
          command('spacewave.second', {
            defaultBindings: [
              comboBinding(
                'second-editor',
                'Ctrl+K',
                CommandFocusContext.EDITOR,
              ),
            ],
          }),
        ),
      ],
      { surface: CommandSurface.WEB, platform: 'other' },
    )

    const key = contextKey(CommandFocusContext.EDITOR, 'ctrl+k')
    const conflict = graph.comboConflicts.get(key)

    expect(graph.comboBindings.has(key)).toBe(false)
    expect(conflict).toBeDefined()
    expect(conflict?.context).toBe(CommandFocusContext.EDITOR)
    expect(conflict?.kind).toBe('combo')
    expect(conflict?.key).toBe('ctrl+k')
    expect(conflict?.bindings.map((binding) => binding.commandId)).toEqual([
      'spacewave.first',
      'spacewave.second',
    ])
    expect(graph.conflicts).toEqual([conflict])
  })

  it('builds sequence bindings into a trie and expands Leader to Ctrl+Space by default', () => {
    const graph = resolveKeybindings(
      [
        commandState(
          command('spacewave.sequence.open', {
            defaultBindings: [sequenceBinding('leader-open', ['Leader', 'O'])],
          }),
        ),
      ],
      { surface: CommandSurface.WEB, platform: 'mac' },
    )

    const leaderNode = graph.sequenceTrie.children.get('ctrl+space')
    const openNode = leaderNode?.children.get('o')
    const binding = openNode?.bindings[0]

    expect(leaderNode?.step).toBe('ctrl+space')
    expect(openNode?.step).toBe('o')
    expect(binding?.commandId).toBe('spacewave.sequence.open')
    expect(binding?.bindingId).toBe('leader-open')
    expect(binding?.context).toBe(CommandFocusContext.GLOBAL)
    expect(binding?.kind).toBe('sequence')
    expect(binding?.sequence).toEqual(['ctrl+space', 'o'])
    expect(binding?.display).toBe('⌃Space O')
    expect(openNode?.conflicts).toEqual([])
  })

  it('resolves bindings for every typed command focus context', () => {
    const contexts = [
      CommandFocusContext.GLOBAL,
      CommandFocusContext.SHELL_TAB,
      CommandFocusContext.EDITOR,
      CommandFocusContext.LIST,
      CommandFocusContext.CANVAS,
      CommandFocusContext.MODAL,
      CommandFocusContext.TEXT_INPUT,
    ]

    const graph = resolveKeybindings(
      contexts.map((context) =>
        commandState(
          command(`spacewave.context.${context}`, {
            defaultBindings: [
              comboBinding(`binding-${context}`, 'Alt+K', context),
            ],
          }),
        ),
      ),
      { surface: CommandSurface.WEB, platform: 'other' },
    )

    for (const context of contexts) {
      expect(
        graph.comboBindings.get(contextKey(context, 'alt+k'))?.commandId,
      ).toBe(`spacewave.context.${context}`)
    }
  })

  it('selects the most specific active focus context before conflict checks', () => {
    const graph = resolveKeybindings(
      [
        commandState(
          command('spacewave.global.first', {
            defaultBindings: [comboBinding('global-first', 'CmdOrCtrl+K')],
          }),
        ),
        commandState(
          command('spacewave.global.second', {
            defaultBindings: [comboBinding('global-second', 'CmdOrCtrl+K')],
          }),
        ),
        commandState(
          command('notes.insert.link', {
            defaultBindings: [
              comboBinding(
                'editor-link',
                'CmdOrCtrl+K',
                CommandFocusContext.EDITOR,
              ),
            ],
          }),
        ),
      ],
      { surface: CommandSurface.WEB, platform: 'mac' },
    )

    const editorMatch = selectActiveComboMatch(
      graph,
      [
        CommandFocusContext.GLOBAL,
        CommandFocusContext.SHELL_TAB,
        CommandFocusContext.EDITOR,
      ],
      'meta+k',
    )
    const globalMatch = selectActiveComboMatch(
      graph,
      [CommandFocusContext.GLOBAL],
      'meta+k',
    )

    expect(
      graph.comboConflicts.get(
        contextKey(CommandFocusContext.GLOBAL, 'meta+k'),
      ),
    ).toBeDefined()
    expect(editorMatch?.binding?.commandId).toBe('notes.insert.link')
    expect(editorMatch?.conflict).toBeUndefined()
    expect(globalMatch?.binding).toBeUndefined()
    expect(
      globalMatch?.conflict?.bindings.map((binding) => binding.commandId),
    ).toEqual(['spacewave.global.first', 'spacewave.global.second'])
  })

  it('keeps global bindings inert in text inputs without a text-input binding', () => {
    const graph = resolveKeybindings(
      [
        commandState(
          command('spacewave.palette', {
            defaultBindings: [comboBinding('global-palette', 'CmdOrCtrl+K')],
          }),
        ),
      ],
      { surface: CommandSurface.WEB, platform: 'mac' },
    )

    const match = selectActiveComboMatch(
      graph,
      [CommandFocusContext.GLOBAL, CommandFocusContext.TEXT_INPUT],
      'meta+k',
    )

    expect(
      graph.comboBindings.get(contextKey(CommandFocusContext.GLOBAL, 'meta+k'))
        ?.commandId,
    ).toBe('spacewave.palette')
    expect(match).toBeUndefined()
  })

  it('filters sequence prefixes with active focus-context rules at lookup time', () => {
    const graph = resolveKeybindings(
      [
        commandState(
          command('spacewave.global.open', {
            defaultBindings: [sequenceBinding('global-open', ['Leader', 'O'])],
          }),
        ),
        commandState(
          command('notes.insert.link', {
            defaultBindings: [
              sequenceBinding(
                'editor-link',
                ['Leader', 'K'],
                CommandFocusContext.EDITOR,
              ),
            ],
          }),
        ),
      ],
      { surface: CommandSurface.WEB, platform: 'other' },
    )

    const leaderNode = graph.sequenceTrie.children.get('ctrl+space')
    expect(leaderNode?.children.has('o')).toBe(true)
    expect(leaderNode?.children.has('k')).toBe(true)

    const editorLeaderNode = leaderNode
      ? selectActiveSequenceNode(leaderNode, [
          CommandFocusContext.GLOBAL,
          CommandFocusContext.EDITOR,
        ])
      : undefined

    expect(editorLeaderNode?.children.has('o')).toBe(false)
    expect(editorLeaderNode?.children.get('k')?.bindings[0]?.commandId).toBe(
      'notes.insert.link',
    )
  })

  it('shows context labels only when same binding text appears in multiple contexts', () => {
    const graph = resolveKeybindings(
      [
        commandState(
          command('spacewave.palette', {
            defaultBindings: [
              comboBinding('global-palette', 'CmdOrCtrl+K'),
              comboBinding('global-help', 'Ctrl+/', CommandFocusContext.GLOBAL),
            ],
          }),
        ),
        commandState(
          command('notes.insert.link', {
            defaultBindings: [
              comboBinding(
                'editor-link',
                'CmdOrCtrl+K',
                CommandFocusContext.EDITOR,
              ),
            ],
          }),
        ),
      ],
      { surface: CommandSurface.WEB, platform: 'mac' },
    )

    expect(getCommandDisplayBindings(graph, 'spacewave.palette')).toEqual([
      '⌘K anywhere',
      '⌃/',
    ])
    expect(getCommandDisplayBindings(graph, 'notes.insert.link')).toEqual([
      '⌘K in an editor',
    ])
  })

  it('selects one highest-precedence combo for menu display', () => {
    const graph = resolveKeybindings(
      [
        commandState(
          command('spacewave.nav.back', {
            defaultBindings: [
              comboBinding('back-default', 'Alt+ArrowLeft'),
              sequenceBinding('back-sequence', ['Leader', 'B']),
            ],
          }),
        ),
        commandState(
          command('spacewave.nav.back', {
            defaultBindings: [
              comboBinding('back-browser-alias', 'Alt+ArrowLeft'),
            ],
          }),
        ),
        commandState(
          command('spacewave.nav.back', {
            defaultBindings: [
              comboBinding('back-platform-alias', 'Alt+ArrowLeft'),
            ],
          }),
        ),
      ],
      { surface: CommandSurface.WEB, platform: 'mac' },
    )

    expect(getCommandMenuBinding(graph, 'spacewave.nav.back')).toBe('⌥←')
  })

  it('uses the last resolved combo when a command has different menu bindings', () => {
    const graph = resolveKeybindings(
      [
        commandState(
          command('spacewave.nav.forward', {
            defaultBindings: [
              comboBinding('forward-default', 'Alt+ArrowRight'),
              comboBinding('forward-platform', 'Option+ArrowRight'),
            ],
          }),
        ),
      ],
      { surface: CommandSurface.WEB, platform: 'mac' },
    )

    expect(getCommandMenuBinding(graph, 'spacewave.nav.forward')).toBe('⌥→')
  })

  it('applies a local override layer above defaults for clearing, replacement, addition, disabling, and reset fallback', () => {
    const commands = [
      commandState(
        command('spacewave.palette', {
          defaultBindings: [
            comboBinding('palette-default', 'Ctrl+P'),
            comboBinding('palette-alt', 'Ctrl+Shift+P'),
          ],
        }),
      ),
      commandState(
        command('spacewave.quick-open', {
          defaultBindings: [comboBinding('quick-open-default', 'Ctrl+O')],
        }),
      ),
      commandState(
        command('spacewave.disabled', {
          defaultBindings: [comboBinding('disabled-default', 'Ctrl+D')],
        }),
      ),
      commandState(
        command('spacewave.reset', {
          defaultBindings: [comboBinding('reset-default', 'Ctrl+R')],
        }),
      ),
    ]
    const localLayer: KeybindingOverrideLayer = {
      scope: 'local',
      label: 'Local',
      overrideSet: {
        overrides: {
          'spacewave.palette': {
            clearedBindingIds: ['palette-alt'],
            bindings: [comboBinding('palette-local', 'Ctrl+K')],
          },
          'spacewave.quick-open': {
            replaceBindings: true,
            bindings: [sequenceBinding('quick-open-local', ['Leader', 'O'])],
          },
          'spacewave.disabled': {
            disabled: true,
          },
        },
        settings: {},
      },
    }

    const graph = resolveKeybindings(commands, {
      surface: CommandSurface.WEB,
      platform: 'other',
      overrideLayers: [localLayer],
    })

    expect(
      graph.bindingsByCommandId.get('spacewave.palette')?.map((binding) => ({
        id: binding.bindingId,
        display: binding.display,
        layer: binding.sourceLayer,
        label: binding.sourceLayerLabel,
      })),
    ).toEqual([
      {
        id: 'palette-default',
        display: 'Ctrl+P',
        layer: 'default',
        label: 'Default',
      },
      {
        id: 'palette-local',
        display: 'Ctrl+K',
        layer: 'local',
        label: 'Local',
      },
    ])
    expect(
      graph.comboBindings.has(
        contextKey(CommandFocusContext.GLOBAL, 'ctrl+shift+p'),
      ),
    ).toBe(false)
    expect(
      graph.bindingsByCommandId.get('spacewave.quick-open')?.map((binding) => ({
        id: binding.bindingId,
        sequence: binding.sequence,
        layer: binding.sourceLayer,
      })),
    ).toEqual([
      {
        id: 'quick-open-local',
        sequence: ['ctrl+space', 'o'],
        layer: 'local',
      },
    ])
    expect(graph.bindingsByCommandId.has('spacewave.disabled')).toBe(false)
    expect(
      graph.bindingsByCommandId.get('spacewave.reset')?.map((binding) => ({
        id: binding.bindingId,
        layer: binding.sourceLayer,
      })),
    ).toEqual([{ id: 'reset-default', layer: 'default' }])
  })

  it('does not apply account or space layers unless passed and keeps the cascade ready for space over account over local over default', () => {
    const commands = [
      commandState(
        command('spacewave.palette', {
          defaultBindings: [comboBinding('palette-default', 'Ctrl+P')],
        }),
      ),
    ]
    const localLayer: KeybindingOverrideLayer = {
      scope: 'local',
      label: 'Local',
      overrideSet: {
        overrides: {
          'spacewave.palette': {
            replaceBindings: true,
            bindings: [comboBinding('palette-local', 'Ctrl+L')],
          },
        },
        settings: {},
      },
    }
    const accountLayer: KeybindingOverrideLayer = {
      scope: 'account',
      label: 'Account',
      overrideSet: {
        overrides: {
          'spacewave.palette': {
            replaceBindings: true,
            bindings: [comboBinding('palette-account', 'Ctrl+A')],
          },
        },
        settings: {},
      },
    }
    const spaceLayer: KeybindingOverrideLayer = {
      scope: 'space',
      label: 'Space',
      overrideSet: {
        overrides: {
          'spacewave.palette': {
            replaceBindings: true,
            bindings: [comboBinding('palette-space', 'Ctrl+S')],
          },
        },
        settings: {},
      },
    }

    expect(
      getCommandDisplayBindings(
        resolveKeybindings(commands, {
          surface: CommandSurface.WEB,
          platform: 'other',
        }),
        'spacewave.palette',
      ),
    ).toEqual(['Ctrl+P'])
    expect(
      getCommandDisplayBindings(
        resolveKeybindings(commands, {
          surface: CommandSurface.WEB,
          platform: 'other',
          overrideLayers: [localLayer],
        }),
        'spacewave.palette',
      ),
    ).toEqual(['Ctrl+L'])

    const graph = resolveKeybindings(commands, {
      surface: CommandSurface.WEB,
      platform: 'other',
      overrideLayers: [localLayer, accountLayer, spaceLayer],
    })
    const binding = graph.bindingsByCommandId.get('spacewave.palette')?.[0]

    expect(binding?.display).toBe('Ctrl+S')
    expect(binding?.sourceLayer).toBe('space')
    expect(binding?.sourceLayerLabel).toBe('Space')
    expect(
      graph.comboBindings.has(contextKey(CommandFocusContext.GLOBAL, 'ctrl+l')),
    ).toBe(false)
    expect(
      graph.comboBindings.has(contextKey(CommandFocusContext.GLOBAL, 'ctrl+a')),
    ).toBe(false)
  })

  it('keeps higher cascade layers authoritative when account beats local, space beats account, and higher clears or disables lower bindings', () => {
    const commands = [
      commandState(
        command('spacewave.account-wins', {
          defaultBindings: [comboBinding('account-default', 'Ctrl+1')],
        }),
      ),
      commandState(
        command('spacewave.space-wins', {
          defaultBindings: [comboBinding('space-default', 'Ctrl+2')],
        }),
      ),
      commandState(
        command('spacewave.account-clears-local', {
          defaultBindings: [comboBinding('clear-default', 'Ctrl+3')],
        }),
      ),
      commandState(
        command('spacewave.space-clears-account', {
          defaultBindings: [comboBinding('space-clear-default', 'Ctrl+4')],
        }),
      ),
      commandState(
        command('spacewave.account-disables-local', {
          defaultBindings: [comboBinding('account-disable-default', 'Ctrl+5')],
        }),
      ),
      commandState(
        command('spacewave.space-disables-account', {
          defaultBindings: [comboBinding('space-disable-default', 'Ctrl+6')],
        }),
      ),
    ]
    const localLayer: KeybindingOverrideLayer = {
      scope: 'local',
      label: 'Local',
      overrideSet: {
        overrides: {
          'spacewave.account-wins': {
            replaceBindings: true,
            bindings: [comboBinding('account-wins-local', 'Ctrl+L')],
          },
          'spacewave.space-wins': {
            replaceBindings: true,
            bindings: [comboBinding('space-wins-local', 'Ctrl+L')],
          },
          'spacewave.account-clears-local': {
            bindings: [comboBinding('clear-local', 'Ctrl+L')],
          },
          'spacewave.space-clears-account': {
            bindings: [comboBinding('space-clear-local', 'Ctrl+L')],
          },
          'spacewave.account-disables-local': {
            bindings: [comboBinding('account-disable-local', 'Ctrl+L')],
          },
          'spacewave.space-disables-account': {
            bindings: [comboBinding('space-disable-local', 'Ctrl+L')],
          },
        },
        settings: {},
      },
    }
    const accountLayer: KeybindingOverrideLayer = {
      scope: 'account',
      label: 'Account',
      overrideSet: {
        overrides: {
          'spacewave.account-wins': {
            replaceBindings: true,
            bindings: [comboBinding('account-wins-account', 'Ctrl+A')],
          },
          'spacewave.space-wins': {
            replaceBindings: true,
            bindings: [comboBinding('space-wins-account', 'Ctrl+A')],
          },
          'spacewave.account-clears-local': {
            clearedBindingIds: ['clear-local'],
            bindings: [comboBinding('clear-account', 'Ctrl+A')],
          },
          'spacewave.space-clears-account': {
            bindings: [comboBinding('space-clear-account', 'Ctrl+A')],
          },
          'spacewave.account-disables-local': {
            disabled: true,
          },
          'spacewave.space-disables-account': {
            replaceBindings: true,
            bindings: [comboBinding('space-disable-account', 'Ctrl+A')],
          },
        },
        settings: {},
      },
    }
    const spaceLayer: KeybindingOverrideLayer = {
      scope: 'space',
      label: 'Space',
      overrideSet: {
        overrides: {
          'spacewave.space-wins': {
            replaceBindings: true,
            bindings: [comboBinding('space-wins-space', 'Ctrl+S')],
          },
          'spacewave.space-clears-account': {
            clearedBindingIds: ['space-clear-account'],
            bindings: [comboBinding('space-clear-space', 'Ctrl+S')],
          },
          'spacewave.space-disables-account': {
            disabled: true,
          },
        },
        settings: {},
      },
    }

    const graph = resolveKeybindings(commands, {
      surface: CommandSurface.WEB,
      platform: 'other',
      overrideLayers: [localLayer, accountLayer, spaceLayer],
    })
    const resolved = (commandId: string) =>
      graph.bindingsByCommandId.get(commandId)?.map((binding) => ({
        id: binding.bindingId,
        layer: binding.sourceLayer,
        display: binding.display,
      })) ?? []

    expect(resolved('spacewave.account-wins')).toEqual([
      { id: 'account-wins-account', layer: 'account', display: 'Ctrl+A' },
    ])
    expect(resolved('spacewave.space-wins')).toEqual([
      { id: 'space-wins-space', layer: 'space', display: 'Ctrl+S' },
    ])
    expect(resolved('spacewave.account-clears-local')).toEqual([
      { id: 'clear-default', layer: 'default', display: 'Ctrl+3' },
      { id: 'clear-account', layer: 'account', display: 'Ctrl+A' },
    ])
    expect(resolved('spacewave.space-clears-account')).toEqual([
      { id: 'space-clear-default', layer: 'default', display: 'Ctrl+4' },
      { id: 'space-clear-local', layer: 'local', display: 'Ctrl+L' },
      { id: 'space-clear-space', layer: 'space', display: 'Ctrl+S' },
    ])
    expect(resolved('spacewave.account-disables-local')).toEqual([])
    expect(resolved('spacewave.space-disables-account')).toEqual([])
  })
  it('records local same-context combo conflicts without dispatching either conflicting binding', () => {
    const localLayer: KeybindingOverrideLayer = {
      scope: 'local',
      label: 'Local',
      overrideSet: {
        overrides: {
          'spacewave.first': {
            bindings: [
              comboBinding('first-local', 'Ctrl+K', CommandFocusContext.EDITOR),
            ],
          },
          'spacewave.second': {
            bindings: [
              comboBinding(
                'second-local',
                'Ctrl+K',
                CommandFocusContext.EDITOR,
              ),
            ],
          },
        },
        settings: {},
      },
    }
    const graph = resolveKeybindings(
      [
        commandState(command('spacewave.first')),
        commandState(command('spacewave.second')),
      ],
      {
        surface: CommandSurface.WEB,
        platform: 'other',
        overrideLayers: [localLayer],
      },
    )
    const key = contextKey(CommandFocusContext.EDITOR, 'ctrl+k')
    const conflict = graph.comboConflicts.get(key)

    expect(graph.comboBindings.has(key)).toBe(false)
    expect(
      conflict?.bindings.map((binding) => ({
        commandId: binding.commandId,
        layer: binding.sourceLayer,
        label: binding.sourceLayerLabel,
      })),
    ).toEqual([
      { commandId: 'spacewave.first', layer: 'local', label: 'Local' },
      { commandId: 'spacewave.second', layer: 'local', label: 'Local' },
    ])
    expect(graph.conflicts).toEqual([conflict])
  })
  it('resolves leader and which-key settings from the highest override layer', () => {
    const commands = [
      commandState(
        command('spacewave.sequence.open', {
          defaultBindings: [sequenceBinding('leader-open', ['Leader', 'O'])],
        }),
      ),
    ]
    const localLayer: KeybindingOverrideLayer = {
      scope: 'local',
      label: 'Local',
      overrideSet: {
        overrides: {},
        settings: {
          leaderCombo: 'Alt+Space',
          whichKeyDelayMs: 25,
        },
      },
    }
    const accountLayer: KeybindingOverrideLayer = {
      scope: 'account',
      label: 'Account',
      overrideSet: {
        overrides: {},
        settings: {
          leaderCombo: 'Ctrl+Alt+Space',
        },
      },
    }
    const spaceLayer: KeybindingOverrideLayer = {
      scope: 'space',
      label: 'Space',
      overrideSet: {
        overrides: {},
        settings: {
          whichKeyDelayMs: 125,
        },
      },
    }

    const graph = resolveKeybindings(commands, {
      surface: CommandSurface.WEB,
      platform: 'other',
      overrideLayers: [localLayer, accountLayer, spaceLayer],
    })
    const leaderNode = graph.sequenceTrie.children.get('ctrl+alt+space')

    expect(graph.leaderCombo).toBe('Ctrl+Alt+Space')
    expect(graph.whichKeyDelayMs).toBe(125)
    expect(leaderNode?.children.get('o')?.bindings[0]?.commandId).toBe(
      'spacewave.sequence.open',
    )
    expect(graph.sequenceTrie.children.has('alt+space')).toBe(false)
  })

  it('lets the key a person set beat a built-in default on the same key', () => {
    const commands = [
      commandState(
        command('builtin.search', {
          defaultBindings: [comboBinding('default', 'CmdOrCtrl+K')],
        }),
      ),
      commandState(command('notes.link')),
    ]
    const account: KeybindingOverrideLayer = {
      scope: 'account',
      label: 'Account',
      overrideSet: {
        settings: {},
        overrides: {
          'notes.link': {
            replaceBindings: true,
            bindings: [comboBinding('mine', 'CmdOrCtrl+K')],
          },
        },
      },
    }
    const graph = resolveKeybindings(commands, {
      surface: CommandSurface.WEB,
      platform: 'mac',
      overrideLayers: [account],
    })

    expect(graph.conflicts).toEqual([])
    expect(
      selectActiveComboMatch(graph, [CommandFocusContext.GLOBAL], 'meta+k')
        ?.binding?.commandId,
    ).toBe('notes.link')
    const loser = graph.bindingsByCommandId.get('builtin.search')?.[0]
    expect(loser?.shadowedBy).toBe('notes.link')
    // A key that no longer runs the command is not advertised for it.
    expect(getCommandDisplayBindings(graph, 'builtin.search')).toEqual([])
    expect(getCommandMenuBinding(graph, 'builtin.search')).toBeUndefined()
  })

  it('never picks silently between two defaults on one key', () => {
    const graph = resolveKeybindings(
      [
        commandState(
          command('builtin.search', {
            defaultBindings: [comboBinding('default', 'CmdOrCtrl+K')],
          }),
        ),
        commandState(
          command('plugin.search', {
            defaultBindings: [comboBinding('default', 'CmdOrCtrl+K')],
          }),
        ),
      ],
      { surface: CommandSurface.WEB, platform: 'mac' },
    )

    const match = selectActiveComboMatch(
      graph,
      [CommandFocusContext.GLOBAL],
      'meta+k',
    )
    expect(match?.binding).toBeUndefined()
    expect(
      match?.conflict?.bindings.map((binding) => binding.commandId).sort(),
    ).toEqual(['builtin.search', 'plugin.search'])
  })

  it('resolves commands that are not usable right now only when asked', () => {
    const commands = [
      commandState(
        command('canvas.zoom', {
          defaultBindings: [comboBinding('default', 'CmdOrCtrl++')],
        }),
        { active: false },
      ),
    ]
    const dispatch = resolveKeybindings(commands, {
      surface: CommandSurface.WEB,
      platform: 'mac',
    })
    const editor = resolveKeybindings(commands, {
      surface: CommandSurface.WEB,
      platform: 'mac',
      includeInactive: true,
    })

    expect(dispatch.bindingsByCommandId.has('canvas.zoom')).toBe(false)
    expect(editor.bindingsByCommandId.get('canvas.zoom')?.[0]?.display).toBe(
      '⌘+',
    )
  })

  it('lists the shortcuts that run for a focus, nearest place first', () => {
    const graph = resolveKeybindings(
      [
        commandState(
          command('shell.palette', {
            defaultBindings: [comboBinding('default', 'CmdOrCtrl+K')],
          }),
        ),
        commandState(
          command('shell.help', {
            defaultBindings: [comboBinding('default', '?')],
          }),
        ),
        commandState(
          command('notes.link', {
            defaultBindings: [
              comboBinding(
                'default',
                'CmdOrCtrl+K',
                CommandFocusContext.EDITOR,
              ),
            ],
          }),
        ),
        commandState(
          command('canvas.zoom', {
            defaultBindings: [
              comboBinding(
                'default',
                'CmdOrCtrl+0',
                CommandFocusContext.CANVAS,
              ),
            ],
          }),
        ),
      ],
      { surface: CommandSurface.WEB, platform: 'mac' },
    )

    expect(
      listActiveBindings(graph, [
        CommandFocusContext.GLOBAL,
        CommandFocusContext.SHELL_TAB,
      ]).map((binding) => binding.commandId),
    ).toEqual(['shell.palette', 'shell.help'])
    // In an editor the editor's own key hides the wider one, and bare keys
    // that would type a character do not run.
    expect(
      listActiveBindings(graph, [
        CommandFocusContext.GLOBAL,
        CommandFocusContext.EDITOR,
      ]).map((binding) => binding.commandId),
    ).toEqual(['notes.link'])
  })
})
