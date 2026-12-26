import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { CommandFocusContext } from '@s4wave/sdk/command/command.pb.js'

import { resolveFocusContextsForTarget } from './focus-context.js'
import {
  LIST_COMMAND_BINDINGS,
  listCommandStates,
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

describe('LIST_COMMAND_BINDINGS', () => {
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

  it('activates CommandFocusContext.LIST on focus and clears it on blur in List and Tree', () => {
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
    expect(resolveFocusContextsForTarget(treeEl)).toContain(
      CommandFocusContext.LIST,
    )
    fireEvent.blur(treeEl)
    expect(resolveFocusContextsForTarget(treeEl)).not.toContain(
      CommandFocusContext.LIST,
    )
  })

  it('shows the shared list bindings in ShortcutsCheatSheet when LIST is active', () => {
    render(
      <ShortcutsCheatSheet
        open
        onOpenChange={() => {}}
        focusContexts={[CommandFocusContext.GLOBAL, CommandFocusContext.LIST]}
        onCustomize={() => {}}
      />,
    )

    expect(screen.getByText('In a list')).toBeTruthy()
    for (const entry of LIST_COMMAND_BINDINGS) {
      expect(screen.getByText(entry.label)).toBeTruthy()
    }
    expect(listCommandStates().length).toBe(LIST_COMMAND_BINDINGS.length)
  })
})
