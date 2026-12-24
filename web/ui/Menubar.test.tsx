import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuSub,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from './DropdownMenu.js'
import {
  Menubar,
  MenubarContent,
  MenubarMenu,
  MenubarSub,
  MenubarSubTrigger,
  MenubarTrigger,
} from './Menubar.js'

describe('a disabled submenu', () => {
  afterEach(cleanup)

  // expectDimmed checks that the named submenu looks and acts unavailable.
  const expectDimmed = (name: string) => {
    const trigger = screen.getByText(name)
    expect(trigger.hasAttribute('data-disabled')).toBe(true)
    expect(trigger.className).toContain('data-[disabled]:opacity-50')
    expect(trigger.className).toContain('data-[disabled]:pointer-events-none')
  }

  it('is dimmed in a menubar', () => {
    render(
      <Menubar value="app">
        <MenubarMenu value="app">
          <MenubarTrigger>App</MenubarTrigger>
          <MenubarContent>
            <MenubarSub>
              <MenubarSubTrigger disabled>Tools</MenubarSubTrigger>
            </MenubarSub>
          </MenubarContent>
        </MenubarMenu>
      </Menubar>,
    )
    expectDimmed('Tools')
  })

  it('is dimmed in a dropdown', () => {
    render(
      <DropdownMenu open>
        <DropdownMenuTrigger>Open</DropdownMenuTrigger>
        <DropdownMenuContent>
          <DropdownMenuSub>
            <DropdownMenuSubTrigger disabled>More</DropdownMenuSubTrigger>
          </DropdownMenuSub>
        </DropdownMenuContent>
      </DropdownMenu>,
    )
    expectDimmed('More')
  })
})
