import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import {
  $getRoot,
  $getSelection,
  $isElementNode,
  $isRangeSelection,
  UNDO_COMMAND,
  type LexicalEditor,
} from 'lexical'
import { afterEach, describe, expect, it, vi } from 'vitest'

// access is the typed handle resource the view opens the note's source with.
const access = vi.hoisted(() => ({ current: null as unknown }))
vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: () => access.current,
}))
vi.mock('@s4wave/web/command/useCommand.js', () => ({ useCommand: vi.fn() }))
const toastError = vi.hoisted(() => vi.fn())
vi.mock('@s4wave/web/ui/toast.js', () => ({ toast: { error: toastError } }))

import NoteContentView from './NoteContentView.js'
import { NoteStore } from './note-store-fixture.js'

const path = 'docs/note.md'
const world = { value: null, loading: false, error: null, retry: vi.fn() }

// openNote renders the real editor over a store that holds text.
async function openNote(text: string, editing = false) {
  const store = new NoteStore({ [path]: text, 'docs/other.md': 'other' })
  access.current = {
    value: store.root,
    loading: false,
    error: null,
    retry: vi.fn(),
  }
  const view = render(
    <NoteContentView
      worldState={world as never}
      sourceRef="files/-/docs"
      noteName="note.md"
      editing={editing}
      onToggleEdit={vi.fn()}
    />,
  )
  const field = await screen.findByLabelText<HTMLTextAreaElement>(
    editing ? 'Note source' : 'Note editor',
  )
  const editor: LexicalEditor = Reflect.get(field, '__lexicalEditor')
  return { ...view, store, field, editor }
}

// typeAtEnd types text at the end of the note's last line.
async function typeAtEnd(editor: LexicalEditor, text: string) {
  await act(async () => {
    editor.update(
      () => {
        $getRoot().selectEnd()
        const selection = $getSelection()
        if ($isRangeSelection(selection)) selection.insertText(text)
      },
      { discrete: true },
    )
  })
}

// change runs a store change and lets the editor's watch deliver it.
async function change(run: () => void) {
  await act(async () => {
    run()
    await new Promise((resolve) => setTimeout(resolve, 20))
  })
}

const conflict = () =>
  screen.queryByRole('region', { name: 'Note changed elsewhere' })
const press = (name: string) =>
  fireEvent.click(screen.getByRole('button', { name }))

// openConflict leaves a draft beside another client's line.
async function openConflict() {
  const note = await openNote('first line')
  await typeAtEnd(note.editor, ' draft')
  await change(() => note.store.write(path, 'first line\n\nadded elsewhere'))
  expect(conflict()).not.toBeNull()
  return note
}

describe('a note that changes elsewhere', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('shows the other line in a clean editor, and the next save keeps it', async () => {
    // Another client appends a line while nothing is unsaved.
    const { store, field, editor } = await openNote('first line')
    await change(() => store.write(path, 'first line\n\nadded elsewhere'))
    expect(field.textContent).toContain('added elsewhere')
    expect(conflict()).toBeNull()

    // Loading the line is not an edit.
    fireEvent.blur(field)
    await change(() => {})
    expect(store.uploads).toHaveLength(0)

    // The person's next save holds both.
    await typeAtEnd(editor, ' and mine')
    fireEvent.blur(field)
    await screen.findByText('Saved')
    expect(store.read(path)).toBe('first line\n\nadded elsewhere and mine')
  })

  it('keeps an outside line added between two saves', async () => {
    // Type a word and let it save.
    const { store, field, editor } = await openNote('first line')
    await typeAtEnd(editor, ' one')
    fireEvent.blur(field)
    await screen.findByText('Saved')

    // Add a line from outside, then type a second word.
    await change(() => store.write(path, `${store.read(path)}\n\noutside`))
    await typeAtEnd(editor, ' two')
    fireEvent.blur(field)
    await waitFor(() =>
      expect(store.read(path)).toBe('first line one\n\noutside two'),
    )
  })

  it('keeps the cursor beside the same text and starts undo over', async () => {
    // Put the cursor inside the first line.
    const { store, editor } = await openNote('first line\n\nlast line')
    await act(async () => {
      editor.update(
        () => {
          const block = $getRoot().getFirstChild()
          if ($isElementNode(block)) block.getAllTextNodes()[0].select(5, 5)
        },
        { discrete: true },
      )
    })

    // Another client adds a line above it.
    await change(() => store.write(path, 'new top\n\nfirst line\n\nlast line'))
    editor.getEditorState().read(() => {
      const selection = $getSelection()
      if (!$isRangeSelection(selection)) throw new Error('no cursor')
      expect(selection.anchor.getNode().getTextContent()).toBe('first line')
      expect(selection.anchor.offset).toBe(5)
    })

    // Undo cannot take the other client's line away.
    await act(async () => {
      editor.dispatchCommand(UNDO_COMMAND, undefined)
    })
    expect(editor.getRootElement()?.textContent).toContain('new top')
  })

  it('never saves a draft over the other line, and shows both', async () => {
    // Draft, then let another client append a line before the save.
    const { store, field, editor } = await openConflict()

    // Neither the save nor another edit writes anything, and the choices stay
    // in place when pressing one takes the focus from the editor.
    fireEvent.blur(field)
    expect(conflict()).not.toBeNull()
    await typeAtEnd(editor, ' more')
    fireEvent.blur(field)
    await change(() => {})
    expect(store.uploads).toHaveLength(0)
    expect(store.read(path)).toBe('first line\n\nadded elsewhere')

    // The draft stays in the editor beside the other version's line.
    expect(field.textContent).toContain('first line draft more')
    const differences = screen.getByRole('group', { name: 'Differences' })
    expect(differences.textContent).toContain('Theirsadded elsewhere')
    expect(differences.textContent).toContain('Yoursfirst line draft more')
  })

  it('stops the debounced autosave as well', async () => {
    const { store, editor } = await openNote('first line')
    vi.useFakeTimers()
    try {
      await typeAtEnd(editor, ' draft')
      store.write(path, 'theirs')
      await act(() => vi.advanceTimersByTimeAsync(5000))
    } finally {
      vi.useRealTimers()
    }
    expect(store.read(path)).toBe('theirs')
    expect(conflict()).not.toBeNull()
  })

  it('stops a save that the store refuses before the watch reports the change', async () => {
    // Another client writes while the editor's upload is on its way.
    const { store, field, editor } = await openNote('first line')
    store.beforeCommit = async () => {
      store.beforeCommit = async () => {}
      store.write(path, 'theirs')
    }
    await typeAtEnd(editor, ' draft')
    fireEvent.blur(field)
    await waitFor(() => expect(conflict()).not.toBeNull())
    expect(store.uploads).toHaveLength(1)
    expect(store.read(path)).toBe('theirs')
    expect(field.textContent).toContain('first line draft')
    expect(screen.queryByText(/Failed to save/)).toBeNull()
  })

  it.each([
    ['Keep both', 'first line draft\n\nadded elsewhere'],
    ['Use theirs', 'first line\n\nadded elsewhere'],
    ['Save over theirs', 'first line draft'],
  ])('resolves with %s and resumes saving', async (choice, want) => {
    // Choose, and require the editor and the file to hold the result.
    const { store, field, editor } = await openConflict()
    press(choice)
    await waitFor(() => expect(conflict()).toBeNull())
    await waitFor(() =>
      expect(field.textContent).toBe(want.replaceAll('\n', '')),
    )
    expect(store.read(path)).toBe(want)

    // Ordinary saving works again.
    await typeAtEnd(editor, ' again')
    fireEvent.blur(field)
    await waitFor(() => expect(store.read(path)).toBe(`${want} again`))
    await screen.findByText('Saved')
    expect(conflict()).toBeNull()
  })

  it.each(['Keep both', 'Save over theirs'])(
    'asks again when a third version lands during %s',
    async (choice) => {
      const { store, field } = await openConflict()
      store.beforeCommit = async () => {
        store.beforeCommit = async () => {}
        store.write(path, 'third version')
      }
      press(choice)
      await waitFor(() =>
        expect(
          screen.getByRole('group', { name: 'Differences' }).textContent,
        ).toContain('third version'),
      )
      expect(store.read(path)).toBe('third version')
      expect(field.textContent).toContain('first line draft')
    },
  )

  it('keeps the conflict and says why when the chosen write fails', async () => {
    const { store } = await openConflict()
    store.beforeCommit = async () => {
      store.beforeCommit = async () => {}
      throw new Error('disk full')
    }
    press('Keep both')
    await screen.findByText('Failed to save note: disk full')
    expect(conflict()).not.toBeNull()

    // The same choice works once the store does.
    press('Keep both')
    await waitFor(() => expect(conflict()).toBeNull())
    expect(store.read(path)).toBe('first line draft\n\nadded elsewhere')
  })

  it('keeps the text of a note deleted elsewhere until it is saved again', async () => {
    const { store, field } = await openNote('first line')
    await change(() => store.remove(path))
    expect(screen.getByText(/deleted elsewhere/)).toBeDefined()
    expect(field.textContent).toBe('first line')
    press('Save it again')
    await waitFor(() => expect(store.read(path)).toBe('first line'))
    await waitFor(() => expect(conflict()).toBeNull())
  })

  it('follows and protects the source editor too', async () => {
    // A clean source editor shows the other line and keeps the cursor.
    const { store, field } = await openNote('first line\n', true)
    act(() => field.focus())
    field.setSelectionRange(5, 5)
    fireEvent.select(field)
    await change(() => store.write(path, 'top\nfirst line\n'))
    expect(field.value).toBe('top\nfirst line\n')
    expect(field.selectionStart).toBe(9)

    // A draft there survives a change, and its save on blur writes nothing.
    fireEvent.change(field, { target: { value: 'top\nfirst line\nmine\n' } })
    await change(() => store.write(path, 'top\nfirst line\ntheirs\n'))
    fireEvent.blur(field)
    await change(() => {})
    expect(field.value).toBe('top\nfirst line\nmine\n')
    expect(store.uploads).toHaveLength(0)

    // Keeping both writes and shows both lines.
    press('Keep both')
    await waitFor(() =>
      expect(store.read(path)).toBe('top\nfirst line\nmine\ntheirs\n'),
    )
    await waitFor(() => expect(field.value).toBe(store.read(path)))
  })

  it('ignores a change to another note', async () => {
    const { store, editor } = await openNote('first line')
    await typeAtEnd(editor, ' draft')
    await change(() => store.write('docs/other.md', 'changed'))
    expect(conflict()).toBeNull()
  })

  it('releases its watch and handles when the note closes', async () => {
    // Close the note, and require every handle back.
    const { store, unmount } = await openNote('first line')
    expect(store.openWatches).toBe(1)
    unmount()
    await waitFor(() => expect(store.openWatches).toBe(0))
    expect(store.openHandles).toBe(0)

    // A later change reaches nothing.
    await change(() => store.write(path, 'later'))
    expect(store.openHandles).toBe(0)
    expect(toastError).not.toHaveBeenCalled()
  })

  it('offers the draft when the note closes before a choice', async () => {
    const { unmount } = await openConflict()
    unmount()
    expect(toastError).toHaveBeenCalledOnce()
    expect(toastError.mock.calls[0][0]).toBe(
      'Your last edits to note.md were not saved.',
    )
  })
})
