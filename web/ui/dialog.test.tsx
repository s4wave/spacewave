import { createRef, useState } from 'react'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it } from 'vitest'

import { Dialog, DialogContent, DialogTitle } from './dialog.js'
import {
  Menubar,
  MenubarContent,
  MenubarItem,
  MenubarMenu,
  MenubarSub,
  MenubarSubContent,
  MenubarSubTrigger,
  MenubarTrigger,
} from './Menubar.js'
import { Sheet, SheetContent, SheetTitle } from './sheet.js'
import { Tooltip, TooltipContent, TooltipTrigger } from './tooltip.js'

// Shell opens a finder from a button, and About from a menu or the finder.
function Shell() {
  const [finder, setFinder] = useState(false)
  const [about, setAbout] = useState(false)
  return (
    <>
      <button type="button" onClick={() => setFinder(true)}>
        Find
      </button>
      <button type="button">Elsewhere</button>
      <Menubar>
        <MenubarMenu>
          <MenubarTrigger>Help</MenubarTrigger>
          <MenubarContent>
            <MenubarItem onSelect={() => setAbout(true)}>About</MenubarItem>
            <MenubarSub>
              <MenubarSubTrigger>More</MenubarSubTrigger>
              <MenubarSubContent>
                <MenubarItem onSelect={() => setAbout(true)}>
                  Credits
                </MenubarItem>
              </MenubarSubContent>
            </MenubarSub>
          </MenubarContent>
        </MenubarMenu>
      </Menubar>
      <Dialog open={finder} onOpenChange={setFinder}>
        <DialogContent aria-describedby={undefined}>
          <DialogTitle>Finder</DialogTitle>
          <input aria-label="Filter" ref={(input) => input?.focus()} />
          <button
            type="button"
            onClick={() => {
              setAbout(true)
              setFinder(false)
            }}
          >
            Open About
          </button>
          <button
            type="button"
            onClick={() => {
              setFinder(false)
              setTimeout(() => screen.getByText('Elsewhere').focus())
            }}
          >
            Go elsewhere
          </button>
        </DialogContent>
      </Dialog>
      <Dialog open={about} onOpenChange={setAbout}>
        <DialogContent aria-describedby={undefined}>
          <DialogTitle>About this app</DialogTitle>
        </DialogContent>
      </Dialog>
    </>
  )
}

// Docs opens a drawer inside its own element, and a finder from the drawer. The
// drawer closes once the finder is open, as it does while it animates away.
function Docs() {
  const [container, setContainer] = useState<HTMLElement | null>(null)
  const [drawer, setDrawer] = useState(false)
  const [finder, setFinder] = useState(false)
  return (
    <div ref={setContainer}>
      <button type="button" onClick={() => setDrawer(true)}>
        Contents
      </button>
      <Sheet open={drawer} onOpenChange={setDrawer}>
        <SheetContent portalContainer={container} aria-describedby={undefined}>
          <SheetTitle>Documentation</SheetTitle>
          <button type="button" onClick={() => setFinder(true)}>
            Search
          </button>
        </SheetContent>
      </Sheet>
      <Dialog open={finder} onOpenChange={setFinder}>
        <DialogContent aria-describedby={undefined}>
          <DialogTitle>Finder</DialogTitle>
          <button type="button" onClick={() => setDrawer(false)}>
            Hide contents
          </button>
        </DialogContent>
      </Dialog>
    </div>
  )
}

describe('DialogContent', () => {
  afterEach(cleanup)

  // focused waits for the named button to hold the keyboard.
  const focused = (name: string) =>
    waitFor(() => {
      expect(document.activeElement?.tagName).toBe('BUTTON')
      expect(document.activeElement?.textContent).toBe(name)
    })

  it('returns focus to what opened it when a child takes focus first', async () => {
    const user = userEvent.setup()
    render(<Shell />)
    await user.click(screen.getByText('Find'))
    expect(document.activeElement).toBe(screen.getByLabelText('Filter'))
    await user.keyboard('{Escape}')
    await focused('Find')
  })

  it('returns focus to the menu whose item opened it', async () => {
    const user = userEvent.setup()
    render(<Shell />)
    screen.getByText('Help').focus()
    await user.keyboard('{Enter}')
    await user.click(await screen.findByText('About'))
    await screen.findByText('About this app')
    await user.keyboard('{Escape}')
    await focused('Help')
  })

  it('returns focus to the menu bar when a nested menu opened it', async () => {
    const user = userEvent.setup()
    render(<Shell />)
    screen.getByText('Help').focus()
    await user.keyboard('{Enter}')
    ;(await screen.findByText('More')).focus()
    await user.keyboard('{ArrowRight}')
    await user.click(await screen.findByText('Credits'))
    await screen.findByText('About this app')
    await user.keyboard('{Escape}')
    await focused('Help')
  })

  it('returns focus past a drawer that opened inside the page', async () => {
    const user = userEvent.setup()
    render(<Docs />)
    await user.click(screen.getByText('Contents'))
    await user.click(await screen.findByText('Search'))
    await user.click(await screen.findByText('Hide contents'))
    await waitFor(() => expect(screen.queryByText('Documentation')).toBeNull())
    await user.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByText('Finder')).toBeNull())
    await focused('Contents')
  })

  it('gives its element to the ref a caller passes', () => {
    const dialog = createRef<HTMLDivElement>()
    const sheet = createRef<HTMLDivElement>()
    render(
      <>
        <Dialog open>
          <DialogContent ref={dialog} aria-describedby={undefined}>
            <DialogTitle>Finder</DialogTitle>
          </DialogContent>
        </Dialog>
        <Sheet open>
          <SheetContent ref={sheet} aria-describedby={undefined}>
            <SheetTitle>Documentation</SheetTitle>
          </SheetContent>
        </Sheet>
      </>,
    )
    expect(dialog.current?.dataset.slot).toBe('dialog-content')
    expect(sheet.current?.dataset.slot).toBe('sheet-content')
  })

  it('returns focus past a dialog that closed as it opened', async () => {
    const user = userEvent.setup()
    render(<Shell />)
    await user.click(screen.getByText('Find'))
    await user.click(screen.getByText('Open About'))
    await screen.findByText('About this app')
    await user.keyboard('{Escape}')
    await focused('Find')
  })

  it('returns focus to the list when its row was replaced', async () => {
    const user = userEvent.setup()
    const list = (version: number, open: boolean) => (
      <>
        <div role="listbox" tabIndex={-1} aria-label="Files">
          <div role="option" aria-selected key={version} tabIndex={0}>
            Row
          </div>
        </div>
        <Dialog open={open}>
          <DialogContent aria-describedby={undefined}>
            <DialogTitle>Finder</DialogTitle>
          </DialogContent>
        </Dialog>
      </>
    )
    const view = render(list(1, false))
    await user.click(screen.getByText('Row'))
    view.rerender(list(1, true))
    view.rerender(list(2, true))
    view.rerender(list(2, false))
    await waitFor(() =>
      expect(document.activeElement?.getAttribute('aria-label')).toBe('Files'),
    )
  })

  it('opens a tooltip for a keyboard visit, not for returned focus', async () => {
    const user = userEvent.setup()
    const view = (open: boolean) => (
      <>
        <button type="button">Before</button>
        <Tooltip>
          <TooltipTrigger>Rename</TooltipTrigger>
          <TooltipContent>Rename space</TooltipContent>
        </Tooltip>
        <Dialog open={open}>
          <DialogContent aria-describedby={undefined}>
            <DialogTitle>Finder</DialogTitle>
          </DialogContent>
        </Dialog>
      </>
    )
    const { rerender } = render(view(false))
    await user.click(screen.getByText('Rename'))
    rerender(view(true))
    rerender(view(false))
    await focused('Rename')
    expect(screen.queryByRole('tooltip')).toBeNull()
    screen.getByText('Before').focus()
    await user.tab()
    expect(await screen.findByRole('tooltip')).toBeTruthy()
  })

  it('leaves focus where the closing action put it', async () => {
    const user = userEvent.setup()
    render(<Shell />)
    await user.click(screen.getByText('Find'))
    await user.click(screen.getByText('Go elsewhere'))
    await focused('Elsewhere')
    await new Promise((resolve) => setTimeout(resolve, 20))
    await focused('Elsewhere')
  })
})
