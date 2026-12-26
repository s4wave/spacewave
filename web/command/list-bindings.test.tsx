import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { CommandFocusContext } from '@s4wave/sdk/command/command.pb.js'

import { resolveFocusContextsForTarget } from './focus-context.js'
import {
  LIST_COMMAND_BINDINGS,
  matchListCommandAction,
} from './list-bindings.js'
import { ShortcutsCheatSheet } from './ShortcutsCheatSheet.js'
import { List } from '@s4wave/web/ui/list/List.js'
import { useListState } from '@s4wave/web/ui/list/ListState.js'
import { Tree } from '@s4wave/web/ui/tree/Tree.js'
import { useTreeState } from '@s4wave/web/ui/tree/TreeState.js'

vi.mock('./command-context.js', () => ({
  useCommands: () => [],
}))

vi.mock('./useLocalKeybindingOverrides.js', () => ({
  useLocalKeybindingOverrides: () => ({ layer: undefined }),
}))

vi.mock('./useAccountKeybindingOverrides.js', () => ({
  useAccountKeybindingOverrides: () => ({ layer: undefined }),
}))

// shortcutKeys opens the cheat sheet in context and returns the keys it shows
// for each command label.
function shortcutKeys(context: CommandFocusContext): Record<string, string> {
  render(
    <ShortcutsCheatSheet
      open
      onOpenChange={() => {}}
      focusContexts={[CommandFocusContext.GLOBAL, context]}
      onCustomize={() => {}}
    />,
  )
  return Object.fromEntries(
    screen.getAllByRole('listitem').map((row) => {
      const [label, keys] = row.children
      return [label.textContent ?? '', keys.textContent ?? '']
    }),
  )
}

describe('LIST_COMMAND_BINDINGS', () => {
  afterEach(cleanup)

  it('matches list and tree keys from the shared table', () => {
    expect(
      matchListCommandAction(
        {
          key: 'ArrowDown',
          ctrlKey: false,
          metaKey: false,
          shiftKey: false,
          altKey: false,
        },
        'list',
      )?.action,
    ).toBe('move-down')
    expect(
      matchListCommandAction(
        {
          key: 'a',
          ctrlKey: true,
          metaKey: false,
          shiftKey: false,
          altKey: false,
        },
        'list',
      )?.action,
    ).toBe('select-all')
    expect(
      matchListCommandAction(
        {
          key: 'o',
          ctrlKey: true,
          metaKey: false,
          shiftKey: false,
          altKey: false,
        },
        'list',
      )?.action,
    ).toBe('open')
    expect(
      matchListCommandAction(
        {
          key: 'ArrowRight',
          ctrlKey: false,
          metaKey: false,
          shiftKey: false,
          altKey: false,
        },
        'tree',
      )?.action,
    ).toBe('expand-or-child')
    expect(
      matchListCommandAction(
        {
          key: 'ArrowRight',
          ctrlKey: false,
          metaKey: false,
          shiftKey: false,
          altKey: false,
        },
        'list',
      ),
    ).toBeUndefined()
  })

  it('activates LIST in a focused List and TREE in a focused Tree', () => {
    function SimpleRow({ item }: { item: { id: string } }) {
      return <div>{item.id}</div>
    }
    function Harness() {
      const listState = useListState(null, 'list')
      const treeState = useTreeState(null, 'tree')
      return (
        <div>
          <List
            items={[{ id: '1' }]}
            rowComponent={SimpleRow}
            state={listState}
          />
          <Tree nodes={[{ id: 'root', name: 'Root' }]} state={treeState} />
        </div>
      )
    }
    const { container } = render(<Harness />)

    const listEl = container.querySelector('[role="rowgroup"]') as HTMLElement
    fireEvent.blur(listEl)
    expect(resolveFocusContextsForTarget(listEl)).not.toContain(
      CommandFocusContext.LIST,
    )
    fireEvent.focus(listEl)
    expect(resolveFocusContextsForTarget(listEl)).toContain(
      CommandFocusContext.LIST,
    )
    fireEvent.blur(listEl)
    expect(resolveFocusContextsForTarget(listEl)).not.toContain(
      CommandFocusContext.LIST,
    )

    const treeEl = container.querySelector('[role="tree"]') as HTMLElement
    expect(resolveFocusContextsForTarget(treeEl)).not.toContain(
      CommandFocusContext.LIST,
    )
    fireEvent.focus(treeEl)
    expect(resolveFocusContextsForTarget(treeEl)).toEqual([
      CommandFocusContext.GLOBAL,
      CommandFocusContext.TREE,
    ])
    fireEvent.blur(treeEl)
    expect(resolveFocusContextsForTarget(treeEl)).toEqual([
      CommandFocusContext.GLOBAL,
    ])
  })

  it.each([
    ['list', CommandFocusContext.LIST, 'In a list'],
    ['tree', CommandFocusContext.TREE, 'In a tree'],
  ] as const)(
    'shows only the %s bindings in the cheat sheet of a %s',
    (scope, context, place) => {
      const shown = Object.keys(shortcutKeys(context))
      expect(screen.getByText(place)).toBeTruthy()
      expect(shown.sort()).toEqual(
        LIST_COMMAND_BINDINGS.filter((entry) => entry.scopes.includes(scope))
          .map((entry) => entry.label)
          .sort(),
      )
    },
  )

  it('labels Space with what it does in a list and in a tree', () => {
    const list = shortcutKeys(CommandFocusContext.LIST)
    expect(list['Open selected']).toContain('Space')
    expect(list['Select all']).toBeDefined()
    expect(list['Expand or first child']).toBeUndefined()
    cleanup()

    const tree = shortcutKeys(CommandFocusContext.TREE)
    expect(tree['Expand or select']).toContain('Space')
    expect(tree['Open item']).not.toContain('Space')
    expect(tree['Select all']).toBeUndefined()
  })
})
