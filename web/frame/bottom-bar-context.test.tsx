import { useCallback, useEffect, useMemo, useState } from 'react'
import { describe, it, expect, beforeEach } from 'vitest'
import { render, cleanup, fireEvent, screen } from '@testing-library/react'
import { useBottomBarItems, BottomBarItem } from './bottom-bar-context.js'
import { BottomBarLevel } from './bottom-bar-level.js'
import { BottomBarRoot } from './bottom-bar-root.js'
import { ViewerFrame } from './ViewerFrame.js'
import { Route, Router, Routes } from '../router/router.js'

function TestContextMenuIcon({ className }: { className?: string }) {
  return <span data-testid="test-context-menu-icon" className={className} />
}

// ItemButton renders the plain bottom bar button used by most registry tests.
function ItemButton() {
  return <button type="button">Item</button>
}

// SelectableItemButton renders a bottom bar button that reports its selection.
function SelectableItemButton(selected: boolean, onClick: () => void) {
  return (
    <button type="button" onClick={onClick}>
      Item {selected ? 'selected' : 'idle'}
    </button>
  )
}

describe('BottomBarContext', () => {
  beforeEach(() => {
    cleanup()
  })

  describe('BottomBarLevel', () => {
    it('registers a single item', () => {
      const TestComponent = () => {
        const items = useBottomBarItems()
        return <div data-testid="items">{JSON.stringify(items.length)}</div>
      }

      const { getByTestId } = render(
        <BottomBarRoot>
          <BottomBarLevel
            id="item1"
            button={(selected) => (
              <button type="button">Item 1 {selected ? 'on' : 'off'}</button>
            )}
          >
            <TestComponent />
          </BottomBarLevel>
        </BottomBarRoot>,
      )

      expect(getByTestId('items').textContent).toBe('1')
    })

    it('maintains item order from shallow to deep', () => {
      const TestComponent = () => {
        const items = useBottomBarItems()
        return (
          <div data-testid="ids">
            {JSON.stringify(items.map((item) => item.id))}
          </div>
        )
      }

      const { getByTestId } = render(
        <BottomBarRoot>
          <BottomBarLevel
            id="outer"
            button={() => <button type="button">Outer</button>}
          >
            <BottomBarLevel
              id="middle"
              button={() => <button type="button">Middle</button>}
            >
              <BottomBarLevel
                id="inner"
                button={() => <button type="button">Inner</button>}
              >
                <TestComponent />
              </BottomBarLevel>
            </BottomBarLevel>
          </BottomBarLevel>
        </BottomBarRoot>,
      )

      expect(JSON.parse(getByTestId('ids').textContent ?? '')).toEqual([
        'outer',
        'middle',
        'inner',
      ])
    })

    it('preserves button render functions', () => {
      const TestComponent = () => {
        const items = useBottomBarItems()
        const button = items[0]?.button
        return (
          <div>
            <div data-testid="unselected">{button?.(false, () => {}, '')}</div>
            <div data-testid="selected">{button?.(true, () => {}, '')}</div>
          </div>
        )
      }

      const { getByTestId } = render(
        <BottomBarRoot>
          <BottomBarLevel
            id="item"
            button={(selected) => (
              <span>{selected ? 'Selected' : 'Unselected'}</span>
            )}
          >
            <TestComponent />
          </BottomBarLevel>
        </BottomBarRoot>,
      )

      expect(getByTestId('unselected').textContent).toBe('Unselected')
      expect(getByTestId('selected').textContent).toBe('Selected')
    })

    it('registers that a level has an overlay', () => {
      const TestComponent = () => {
        const items = useBottomBarItems()
        return (
          <div data-testid="has-overlay">
            {items[0]?.hasOverlay ? 'yes' : 'no'}
          </div>
        )
      }

      const { getByTestId } = render(
        <BottomBarRoot>
          <BottomBarLevel
            id="item"
            button={ItemButton}
            overlay={<div>Test Overlay</div>}
          >
            <TestComponent />
          </BottomBarLevel>
        </BottomBarRoot>,
      )

      expect(getByTestId('has-overlay').textContent).toBe('yes')
    })

    it('registers typed context menu actions for nested items', () => {
      const TestComponent = () => {
        const item = useBottomBarItems().find((entry) => entry.id === 'inner')
        const action = item?.contextMenuItems?.[0]
        const separator = item?.contextMenuItems?.[1]
        const group = item?.contextMenuItems?.[2]
        const child = group?.type === 'group' ? group.items[0] : undefined

        return (
          <div>
            <div data-testid="menu-label">{item?.contextMenuLabel}</div>
            <div data-testid="action-type">{action?.type}</div>
            <div data-testid="action-label">
              {action?.type === 'action' ? action.label : ''}
            </div>
            <div data-testid="action-icon">
              {action?.type === 'action' && action.icon === TestContextMenuIcon
                ? 'icon'
                : ''}
            </div>
            <div data-testid="separator-type">{separator?.type}</div>
            <div data-testid="group-label">
              {group?.type === 'group' ? group.label : ''}
            </div>
            <div data-testid="child-flags">
              {child?.type === 'action'
                ? `${child.disabled}|${child.variant}|${child.shortcut}`
                : ''}
            </div>
          </div>
        )
      }

      render(
        <BottomBarRoot>
          <BottomBarLevel
            id="outer"
            button={() => <button type="button">Outer</button>}
          >
            <BottomBarLevel
              id="inner"
              button={() => <button type="button">Inner</button>}
              contextMenuLabel="Inner actions"
              contextMenuItems={[
                {
                  type: 'action',
                  id: 'open',
                  label: 'Open Details',
                  icon: TestContextMenuIcon,
                  shortcut: 'Enter',
                  onSelect: () => {},
                },
                { type: 'separator', id: 'divider' },
                {
                  type: 'group',
                  id: 'browse',
                  label: 'Browse',
                  items: [
                    {
                      type: 'action',
                      id: 'child',
                      label: 'Child Object',
                      disabled: true,
                      variant: 'destructive',
                      shortcut: 'B',
                      onSelect: () => {},
                    },
                  ],
                },
              ]}
            >
              <TestComponent />
            </BottomBarLevel>
          </BottomBarLevel>
        </BottomBarRoot>,
      )

      expect(screen.getByTestId('menu-label').textContent).toBe('Inner actions')
      expect(screen.getByTestId('action-type').textContent).toBe('action')
      expect(screen.getByTestId('action-label').textContent).toBe(
        'Open Details',
      )
      expect(screen.getByTestId('action-icon').textContent).toBe('icon')
      expect(screen.getByTestId('separator-type').textContent).toBe('separator')
      expect(screen.getByTestId('group-label').textContent).toBe('Browse')
      expect(screen.getByTestId('child-flags').textContent).toBe(
        'true|destructive|B',
      )
    })

    it('keeps the open overlay live with level state without remounting it', () => {
      let mounts = 0

      // DraftInput holds local state that a remount would discard.
      function DraftInput() {
        const [draft, setDraft] = useState('')
        useEffect(() => {
          mounts += 1
        }, [])
        return (
          <input
            aria-label="Draft"
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
          />
        )
      }

      function TestRoot() {
        const [openMenu, setOpenMenu] = useState('')
        return (
          <BottomBarRoot openMenu={openMenu} setOpenMenu={setOpenMenu}>
            <ViewerFrame>
              <TestComponent />
            </ViewerFrame>
          </BottomBarRoot>
        )
      }

      function TestComponent() {
        const [count, setCount] = useState(0)
        return (
          <BottomBarLevel
            id="item"
            button={SelectableItemButton}
            overlay={
              <div>
                <span>Overlay {count}</span>
                <DraftInput />
              </div>
            }
          >
            <button type="button" onClick={() => setCount((n) => n + 1)}>
              Increment
            </button>
          </BottomBarLevel>
        )
      }

      render(<TestRoot />)

      fireEvent.click(screen.getByText('Item idle'))
      expect(screen.getByText('Overlay 0')).toBeDefined()
      fireEvent.change(screen.getByLabelText('Draft'), {
        target: { value: 'kept' },
      })

      fireEvent.click(screen.getByText('Increment'))
      expect(screen.getByText('Overlay 1')).toBeDefined()
      expect((screen.getByLabelText('Draft') as HTMLInputElement).value).toBe(
        'kept',
      )
      expect(mounts).toBe(1)
    })

    it('closes a portaled overlay on Escape', () => {
      function TestRoot() {
        const [openMenu, setOpenMenu] = useState('')
        return (
          <BottomBarRoot openMenu={openMenu} setOpenMenu={setOpenMenu}>
            <ViewerFrame>
              <BottomBarLevel
                id="item"
                button={SelectableItemButton}
                overlay={<input aria-label="Overlay input" />}
              >
                <div>Child</div>
              </BottomBarLevel>
            </ViewerFrame>
          </BottomBarRoot>
        )
      }

      render(<TestRoot />)

      fireEvent.click(screen.getByText('Item idle'))
      fireEvent.keyDown(screen.getByLabelText('Overlay input'), {
        key: 'Escape',
      })
      expect(screen.queryByLabelText('Overlay input')).toBeNull()
    })

    it('keeps the overlay open when a layer inside it handled Escape', () => {
      function TestRoot() {
        const [openMenu, setOpenMenu] = useState('')
        return (
          <BottomBarRoot openMenu={openMenu} setOpenMenu={setOpenMenu}>
            <ViewerFrame>
              <BottomBarLevel
                id="item"
                button={SelectableItemButton}
                overlay={<input aria-label="Overlay input" />}
              >
                <div>Child</div>
              </BottomBarLevel>
            </ViewerFrame>
          </BottomBarRoot>
        )
      }

      render(<TestRoot />)

      fireEvent.click(screen.getByText('Item idle'))
      // A native listener, as a Radix layer uses, consumes the key first.
      const input = screen.getByLabelText('Overlay input')
      input.addEventListener('keydown', (e) => e.preventDefault())
      fireEvent.keyDown(input, { key: 'Escape' })
      expect(screen.queryByLabelText('Overlay input')).not.toBeNull()
    })

    it('updates button content without unregistering between item revisions', () => {
      const lengths: number[] = []

      function RegistryProbe() {
        lengths.push(useBottomBarItems().length)
        return null
      }

      function RegisteredContentProbe() {
        const item = useBottomBarItems()[0]
        return (
          <div data-testid="registered-button">
            {item?.button(false, () => {}, '')}
          </div>
        )
      }

      function TestItem() {
        const [count, setCount] = useState(0)
        const button = useCallback(
          (_selected: boolean, onClick: () => void) => (
            <button type="button" onClick={onClick}>
              Item {count}
            </button>
          ),
          [count],
        )

        return (
          <BottomBarLevel id="item" button={button}>
            <button type="button" onClick={() => setCount((n) => n + 1)}>
              Update
            </button>
          </BottomBarLevel>
        )
      }

      function TestRoot() {
        const [openMenu, setOpenMenu] = useState('')
        return (
          <BottomBarRoot openMenu={openMenu} setOpenMenu={setOpenMenu}>
            <RegistryProbe />
            <RegisteredContentProbe />
            <ViewerFrame>
              <TestItem />
            </ViewerFrame>
          </BottomBarRoot>
        )
      }

      render(<TestRoot />)

      expect(screen.getByTestId('registered-button').textContent).toBe('Item 0')
      lengths.length = 0

      fireEvent.click(screen.getByText('Update'))
      expect(screen.getByTestId('registered-button').textContent).toBe('Item 1')
      expect(lengths).not.toContain(0)
    })

    it('updates context menu actions without unregistering between item revisions', () => {
      const lengths: number[] = []

      function RegistryProbe() {
        lengths.push(useBottomBarItems().length)
        return null
      }

      function RegisteredContentProbe() {
        const item = useBottomBarItems()[0]
        const action = item?.contextMenuItems?.[0]
        return (
          <div data-testid="registered-action">
            {action?.type === 'action' ? action.label : ''}
          </div>
        )
      }

      function TestItem() {
        const [count, setCount] = useState(0)
        const actions = useMemo(
          () => [
            {
              type: 'action' as const,
              id: 'open',
              label: `Action ${count}`,
              onSelect: () => {},
            },
          ],
          [count],
        )

        return (
          <BottomBarLevel
            id="item"
            button={ItemButton}
            contextMenuItems={actions}
          >
            <button type="button" onClick={() => setCount((n) => n + 1)}>
              Update
            </button>
          </BottomBarLevel>
        )
      }

      render(
        <BottomBarRoot>
          <RegistryProbe />
          <RegisteredContentProbe />
          <ViewerFrame>
            <TestItem />
          </ViewerFrame>
        </BottomBarRoot>,
      )

      expect(screen.getByTestId('registered-action').textContent).toBe(
        'Action 0',
      )
      lengths.length = 0

      fireEvent.click(screen.getByText('Update'))
      expect(screen.getByTestId('registered-action').textContent).toBe(
        'Action 1',
      )
      expect(lengths).not.toContain(0)
    })

    it('removes context menu actions from registered items', () => {
      function RegisteredContentProbe() {
        const item = useBottomBarItems()[0]
        return (
          <div data-testid="has-context-menu">
            {item?.contextMenuItems ? 'yes' : 'no'}
          </div>
        )
      }

      function TestItem() {
        const [enabled, setEnabled] = useState(true)
        const actions = useMemo(
          () => [
            {
              type: 'action' as const,
              id: 'open',
              label: 'Open Details',
              onSelect: () => {},
            },
          ],
          [],
        )

        return (
          <BottomBarLevel
            id="item"
            button={ItemButton}
            contextMenuItems={enabled ? actions : undefined}
          >
            <button type="button" onClick={() => setEnabled(false)}>
              Disable actions
            </button>
          </BottomBarLevel>
        )
      }

      render(
        <BottomBarRoot>
          <RegisteredContentProbe />
          <ViewerFrame>
            <TestItem />
          </ViewerFrame>
        </BottomBarRoot>,
      )

      expect(screen.getByTestId('has-context-menu').textContent).toBe('yes')
      fireEvent.click(screen.getByText('Disable actions'))
      expect(screen.getByTestId('has-context-menu').textContent).toBe('no')
    })

    it('does not update the registry for unchanged inline overlay content', () => {
      const renders = { count: 0 }

      function TestItem() {
        const items = useBottomBarItems()
        renders.count += 1
        if (renders.count > 10) {
          throw new Error('bottom bar registry update loop')
        }

        return (
          <>
            <div data-testid="item-count">{items.length}</div>
            <BottomBarLevel
              id="item"
              button={ItemButton}
              overlay={<div>Overlay</div>}
            >
              <div>Child</div>
            </BottomBarLevel>
          </>
        )
      }

      render(
        <BottomBarRoot>
          <TestItem />
        </BottomBarRoot>,
      )

      expect(screen.getByTestId('item-count').textContent).toBe('1')
      expect(renders.count).toBeLessThan(10)
    })

    it('handles missing overlay', () => {
      const TestComponent = () => {
        const items = useBottomBarItems()
        return (
          <div data-testid="has-overlay">
            {items[0]?.hasOverlay ? 'yes' : 'no'}
          </div>
        )
      }

      const { getByTestId } = render(
        <BottomBarRoot>
          <BottomBarLevel
            id="item"
            button={() => <button type="button">Item</button>}
          >
            <TestComponent />
          </BottomBarLevel>
        </BottomBarRoot>,
      )

      expect(getByTestId('has-overlay').textContent).toBe('no')
    })

    it('returns to the enclosing route from below the level', () => {
      const navigations: string[] = []

      const TestComponent = () => {
        const items = useBottomBarItems()
        const returnToLevel = items[0]?.returnToLevel
        return (
          <button
            type="button"
            data-testid="trigger"
            disabled={!returnToLevel}
            onClick={() => returnToLevel?.()}
          >
            Trigger
          </button>
        )
      }

      const { getByTestId } = render(
        <Router
          path="/u/2/org/acme/so/space-1"
          onNavigate={(to) => navigations.push(to.path)}
        >
          <Routes>
            <Route path="/u/2/*">
              <Routes>
                <Route path="org/:orgId/*">
                  <BottomBarRoot>
                    <BottomBarLevel id="org" button={ItemButton}>
                      <TestComponent />
                    </BottomBarLevel>
                  </BottomBarRoot>
                </Route>
              </Routes>
            </Route>
          </Routes>
        </Router>,
      )

      getByTestId('trigger').click()
      expect(navigations).toEqual(['/u/2/org/acme'])
    })

    it('has no return action at the level or outside a router', () => {
      const TestComponent = () => {
        const items = useBottomBarItems()
        return (
          <div data-testid="has-handler">
            {items.map((item) => (item.returnToLevel ? 'yes' : 'no')).join()}
          </div>
        )
      }

      const { getByTestId } = render(
        <BottomBarRoot>
          <BottomBarLevel id="outside" button={ItemButton}>
            <Router path="/u/2/org/acme" onNavigate={() => {}}>
              <Routes>
                <Route path="/u/2/org/:orgId/*">
                  <BottomBarLevel id="at-level" button={ItemButton}>
                    <BottomBarLevel
                      id="disabled"
                      button={ItemButton}
                      route={null}
                    >
                      <TestComponent />
                    </BottomBarLevel>
                  </BottomBarLevel>
                </Route>
              </Routes>
            </Router>
          </BottomBarLevel>
        </BottomBarRoot>,
      )

      expect(getByTestId('has-handler').textContent).toBe('no,no,no')
    })

    it('returns empty array when used outside BottomBarRoot', () => {
      const TestComponent = () => {
        const items = useBottomBarItems()
        return <div data-testid="count">{items.length}</div>
      }

      const { getByTestId } = render(<TestComponent />)

      expect(getByTestId('count').textContent).toBe('0')
    })

    it('creates independent context trees', () => {
      const TestComponent = ({ testId }: { testId: string }) => {
        const items = useBottomBarItems()
        return (
          <div data-testid={testId}>
            {JSON.stringify(items.map((item: BottomBarItem) => item.id))}
          </div>
        )
      }

      const { getByTestId } = render(
        <div>
          <BottomBarRoot>
            <BottomBarLevel
              id="tree1"
              button={() => <button type="button">Tree 1</button>}
            >
              <TestComponent testId="tree1-result" />
            </BottomBarLevel>
          </BottomBarRoot>
          <BottomBarRoot>
            <BottomBarLevel
              id="tree2"
              button={() => <button type="button">Tree 2</button>}
            >
              <TestComponent testId="tree2-result" />
            </BottomBarLevel>
          </BottomBarRoot>
        </div>,
      )

      expect(JSON.parse(getByTestId('tree1-result').textContent ?? '')).toEqual(
        ['tree1'],
      )
      expect(JSON.parse(getByTestId('tree2-result').textContent ?? '')).toEqual(
        ['tree2'],
      )
    })

    it('button render function receives correct selected state', () => {
      const states: boolean[] = []

      const TestComponent = () => {
        const items = useBottomBarItems()
        const button = items[0]?.button

        void button?.(false, () => {}, '')
        void button?.(true, () => {}, '')
        void button?.(false, () => {}, '')

        return null
      }

      render(
        <BottomBarRoot>
          <BottomBarLevel
            id="item"
            button={(selected) => {
              states.push(selected)
              return <button type="button">{selected ? 'on' : 'off'}</button>
            }}
          >
            <TestComponent />
          </BottomBarLevel>
        </BottomBarRoot>,
      )

      expect(states).toEqual([false, true, false])
    })

    it('handles complex nested structures', () => {
      const TestComponent = ({ level }: { level: string }) => {
        const items = useBottomBarItems()
        return (
          <div data-testid={`level-${level}`}>
            {JSON.stringify({
              count: items.length,
              ids: items.map((item: BottomBarItem) => item.id),
            })}
          </div>
        )
      }

      const { getByTestId } = render(
        <BottomBarRoot>
          <BottomBarLevel
            id="root"
            button={() => <button type="button">Root</button>}
          >
            <TestComponent level="root" />
            <BottomBarLevel
              id="child1"
              button={() => <button type="button">Child 1</button>}
            >
              <TestComponent level="child1" />
              <BottomBarLevel
                id="grandchild"
                button={() => <button type="button">Grandchild</button>}
              >
                <TestComponent level="grandchild" />
              </BottomBarLevel>
            </BottomBarLevel>
            <BottomBarLevel
              id="child2"
              button={() => <button type="button">Child 2</button>}
            >
              <TestComponent level="child2" />
            </BottomBarLevel>
          </BottomBarLevel>
        </BottomBarRoot>,
      )

      // With imperative registration, all items are visible everywhere
      // All TestComponents see the same set of registered items
      const expectedItems = {
        count: 4,
        ids: ['root', 'child1', 'child2', 'grandchild'],
      }

      expect(JSON.parse(getByTestId('level-root').textContent ?? '')).toEqual(
        expectedItems,
      )
      expect(JSON.parse(getByTestId('level-child1').textContent ?? '')).toEqual(
        expectedItems,
      )
      expect(
        JSON.parse(getByTestId('level-grandchild').textContent ?? ''),
      ).toEqual(expectedItems)
      expect(JSON.parse(getByTestId('level-child2').textContent ?? '')).toEqual(
        expectedItems,
      )
    })
  })

  describe('Context Memoization', () => {
    it('context value changes when items change', () => {
      const TestComponent = () => {
        const items = useBottomBarItems()
        return <div data-testid="item-id">{items[0]?.id}</div>
      }

      const buttonFn = () => <button type="button">Item</button>
      const overlayContent = <div>Overlay</div>

      const { getByTestId, rerender } = render(
        <BottomBarRoot>
          <BottomBarLevel id="item" button={buttonFn} overlay={overlayContent}>
            <TestComponent />
          </BottomBarLevel>
        </BottomBarRoot>,
      )

      expect(getByTestId('item-id').textContent).toBe('item')

      rerender(
        <BottomBarRoot>
          <BottomBarLevel id="item" button={buttonFn} overlay={overlayContent}>
            <TestComponent />
          </BottomBarLevel>
        </BottomBarRoot>,
      )

      expect(getByTestId('item-id').textContent).toBe('item')
    })

    it('creates new items array when id changes', () => {
      const TestComponent = () => {
        const items = useBottomBarItems()
        return <div data-testid="item-id">{items[0]?.id}</div>
      }

      const buttonFn = () => <button type="button">Item</button>

      const { getByTestId, rerender } = render(
        <BottomBarRoot>
          <BottomBarLevel id="item1" button={buttonFn}>
            <TestComponent />
          </BottomBarLevel>
        </BottomBarRoot>,
      )

      expect(getByTestId('item-id').textContent).toBe('item1')

      rerender(
        <BottomBarRoot>
          <BottomBarLevel id="item2" button={buttonFn}>
            <TestComponent />
          </BottomBarLevel>
        </BottomBarRoot>,
      )

      expect(getByTestId('item-id').textContent).toBe('item2')
    })

    it('creates new items array when button changes', () => {
      const TestComponent = () => {
        const items = useBottomBarItems()
        return <div data-testid="has-item">{items[0] ? 'yes' : 'no'}</div>
      }

      const buttonFn1 = () => <button type="button">Item 1</button>
      const buttonFn2 = () => <button type="button">Item 2</button>

      const { getByTestId, rerender } = render(
        <BottomBarRoot>
          <BottomBarLevel id="item" button={buttonFn1}>
            <TestComponent />
          </BottomBarLevel>
        </BottomBarRoot>,
      )

      expect(getByTestId('has-item').textContent).toBe('yes')

      rerender(
        <BottomBarRoot>
          <BottomBarLevel id="item" button={buttonFn2}>
            <TestComponent />
          </BottomBarLevel>
        </BottomBarRoot>,
      )

      expect(getByTestId('has-item').textContent).toBe('yes')
    })
  })
})
