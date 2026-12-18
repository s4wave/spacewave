/**
 * E2E tests for Menubar pointer behavior: once one menu is open, moving the
 * pointer onto a sibling trigger switches menus without another click, like
 * native desktop menu bars. Arrow keys switch the same way, and a click
 * outside still closes the bar.
 */
import { describe, it, expect, afterEach } from 'vitest'
import { render, cleanup } from 'vitest-browser-react'
import { page, userEvent } from 'vitest/browser'

import '@s4wave/web/style/app.css'

import {
  Menubar,
  MenubarContent,
  MenubarItem,
  MenubarMenu,
  MenubarTrigger,
} from './Menubar.js'

function TestBar() {
  return (
    <Menubar variant="shell">
      {['File', 'Edit', 'View'].map((name) => (
        <MenubarMenu key={name}>
          <MenubarTrigger asChild>
            <button type="button" className="px-2">
              {name}
            </button>
          </MenubarTrigger>
          <MenubarContent>
            <MenubarItem>{name} item</MenubarItem>
          </MenubarContent>
        </MenubarMenu>
      ))}
    </Menubar>
  )
}

describe('Menubar', () => {
  afterEach(() => void cleanup())

  it('switches menus on hover while one is open', async () => {
    await render(<TestBar />)
    await userEvent.click(page.getByRole('menuitem', { name: 'File' }))
    await expect.element(page.getByText('File item')).toBeVisible()
    await userEvent.hover(page.getByRole('menuitem', { name: 'Edit' }))
    await expect.element(page.getByText('Edit item')).toBeVisible()
    await userEvent.hover(page.getByRole('menuitem', { name: 'View' }))
    await expect.element(page.getByText('View item')).toBeVisible()
  })

  it('switches menus with arrow keys while one is open', async () => {
    await render(<TestBar />)
    await userEvent.click(page.getByRole('menuitem', { name: 'File' }))
    await expect.element(page.getByText('File item')).toBeVisible()
    await userEvent.keyboard('{ArrowRight}')
    await expect.element(page.getByText('Edit item')).toBeVisible()
    await expect.element(page.getByText('File item')).not.toBeInTheDocument()
  })

  it('closes on a click outside', async () => {
    await render(
      <div>
        <TestBar />
        <p className="mt-40">Outside</p>
      </div>,
    )
    await userEvent.click(page.getByRole('menuitem', { name: 'File' }))
    await expect.element(page.getByText('File item')).toBeVisible()
    await userEvent.click(page.getByText('Outside'))
    await expect.element(page.getByText('File item')).not.toBeInTheDocument()
  })
})
