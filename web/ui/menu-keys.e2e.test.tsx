/**
 * E2E tests for keys pressed faster than a menu's timers run: Enter picks the
 * item the arrow key before it moved to.
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render } from 'vitest-browser-react'
import { page, userEvent } from 'vitest/browser'

import '@s4wave/web/style/app.css'

import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuPortal,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from './DropdownMenu.js'
import {
  Menubar,
  MenubarContent,
  MenubarItem,
  MenubarMenu,
  MenubarTrigger,
} from './Menubar.js'

// press sends keys to the focused element in one task, so no timer runs
// between them.
function press(...keys: string[]) {
  for (const key of keys) {
    document.activeElement?.dispatchEvent(
      new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true }),
    )
  }
}

const item = (name: string) => page.getByRole('menuitem', { name })

function TestMenu({ onPick }: { onPick: (name: string) => void }) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger>Open</DropdownMenuTrigger>
      <DropdownMenuContent>
        <DropdownMenuItem onSelect={() => onPick('one')}>One</DropdownMenuItem>
        <DropdownMenuItem disabled>Off</DropdownMenuItem>
        <DropdownMenuItem onSelect={() => onPick('two')}>Two</DropdownMenuItem>
        <DropdownMenuSub>
          <DropdownMenuSubTrigger>More</DropdownMenuSubTrigger>
          <DropdownMenuPortal>
            <DropdownMenuSubContent>
              <DropdownMenuItem onSelect={() => onPick('three')}>
                Three
              </DropdownMenuItem>
              <DropdownMenuItem onSelect={() => onPick('four')}>
                Four
              </DropdownMenuItem>
            </DropdownMenuSubContent>
          </DropdownMenuPortal>
        </DropdownMenuSub>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

async function openMenu() {
  const onPick = vi.fn()
  await render(<TestMenu onPick={onPick} />)
  page.getByRole('button', { name: 'Open' }).element().focus()
  await userEvent.keyboard('{Enter}')
  await expect.element(item('One')).toHaveFocus()
  return onPick
}

describe('menu keys', () => {
  afterEach(() => void cleanup())

  it('picks the item an arrow just moved to, past a disabled one', async () => {
    const onPick = await openMenu()
    press('ArrowDown', 'Enter')
    expect(onPick.mock.calls).toEqual([['two']])
  })

  it('stops at both ends', async () => {
    await openMenu()
    press('ArrowUp')
    await expect.element(item('One')).toHaveFocus()
    press('End', 'ArrowDown')
    await expect.element(item('More')).toHaveFocus()
    press('Home')
    await expect.element(item('One')).toHaveFocus()
  })

  it('moves only the submenu that has the focus', async () => {
    const onPick = await openMenu()
    press('End')
    await userEvent.keyboard('{ArrowRight}')
    await expect.element(item('Three')).toHaveFocus()
    press('ArrowDown', 'Enter')
    expect(onPick.mock.calls).toEqual([['four']])
  })

  it('does the same in a menu bar', async () => {
    const onPick = vi.fn()
    await render(
      <Menubar>
        <MenubarMenu>
          <MenubarTrigger>File</MenubarTrigger>
          <MenubarContent>
            <MenubarItem onSelect={() => onPick('new')}>New</MenubarItem>
            <MenubarItem onSelect={() => onPick('save')}>Save</MenubarItem>
          </MenubarContent>
        </MenubarMenu>
      </Menubar>,
    )
    item('File').element().focus()
    await userEvent.keyboard('{Enter}')
    await expect.element(item('New')).toHaveFocus()
    press('ArrowDown', 'Enter')
    expect(onPick.mock.calls).toEqual([['save']])
  })
})
