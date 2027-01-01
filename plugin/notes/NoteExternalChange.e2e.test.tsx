import { expect, it, vi } from 'vitest'
import { page, userEvent } from 'vitest/browser'
import { render } from 'vitest-browser-react'

import '@s4wave/web/style/app.css'

import { NoteStore } from './note-store-fixture.js'

// access is the typed handle resource the view opens the note's source with.
const access = vi.hoisted(() => ({ current: null as unknown }))
vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: () => access.current,
}))
vi.mock('@s4wave/web/command/useCommand.js', () => ({ useCommand: vi.fn() }))

import NoteContentView from './NoteContentView.js'

// The browser moves real focus and a real cursor, which the DOM tests cannot.
it('keeps the cursor through a load, and takes a pressed choice', async () => {
  // Open a note and put the cursor at the start of a line.
  const text = '# Garden\n\nWater the north bed.\n\n- tomatoes\n- beans\n'
  const path = 'docs/note.md'
  const store = new NoteStore({ [path]: text })
  const source = {
    value: store.root,
    loading: false,
    error: null,
    retry: vi.fn(),
  }
  access.current = source
  await page.viewport(700, 460)
  await render(
    <div className="bg-background-primary h-dvh w-full">
      <NoteContentView
        worldState={source as never}
        sourceRef="files/-/docs"
        noteName="note.md"
        editing={false}
        onToggleEdit={() => {}}
      />
    </div>,
  )
  await userEvent.click(page.getByText('Water the north bed.'))
  await userEvent.keyboard('{Home}')

  // Another client adds a line above it, and typing goes on in the same place.
  const withTop = `Top line\n\n${text}`
  store.write(path, withTop)
  await expect.element(page.getByText('Top line')).toBeVisible()
  await userEvent.keyboard('Now: ')
  await expect
    .element(page.getByText('Now: Water the north bed.'))
    .toBeVisible()

  // Another client appends a line under that draft.
  store.write(path, `${withTop}\nThe soil is dry.\n`)
  const choice = page.getByRole('button', { name: 'Keep both' })
  await expect.element(choice).toBeVisible()
  await page.screenshot({ path: '__screenshots__/notes-conflict/desktop.png' })
  await page.viewport(390, 700)
  await page.screenshot({ path: '__screenshots__/notes-conflict/phone.png' })

  // Pressing the choice writes both lines and shows them.
  await userEvent.click(choice)
  await expect.element(page.getByText('Saved')).toBeVisible()
  await expect
    .element(page.getByLabelText('Note editor').getByText('The soil is dry.'))
    .toBeVisible()
  expect(store.read(path)).toBe(
    `${withTop.replace('Water', 'Now: Water')}\nThe soil is dry.\n`,
  )
})
