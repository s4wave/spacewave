import { describe, it, expect, vi, afterEach } from 'vitest'
import {
  act,
  render,
  screen,
  cleanup,
  fireEvent,
  waitFor,
} from '@testing-library/react'

const mockEditorRender = vi.hoisted(() => vi.fn())

// access is the typed handle resource the view opens the note's source with.
const access = vi.hoisted(() => ({ current: null as unknown }))
vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: () => access.current,
}))

vi.mock('@s4wave/web/ui/toast.js', () => ({ toast: { error: vi.fn() } }))

vi.mock('@s4wave/sdk/space/object-uri.js', () => ({
  parseObjectUri: vi.fn((ref: string) => {
    const parts = ref.split('/-/')
    return { objectKey: parts[0] ?? '', path: parts[1] ?? '' }
  }),
}))

vi.mock('./LexicalEditor.js', () => ({
  default: ({
    content,
    format,
    onSave,
    composerKey,
    onDraftChange,
  }: {
    content: string
    format: string
    onSave: (content: string) => Promise<void>
    composerKey?: string
    onDraftChange?: (content: string) => void
  }) => {
    mockEditorRender()
    return (
      <div
        data-testid="lexical-editor"
        data-content={content}
        data-format={format}
        data-composer-key={composerKey}
      >
        <button
          type="button"
          onClick={() => void onSave('saved-content').catch(() => {})}
        >
          mock-save
        </button>
        <button
          type="button"
          onClick={() => void onSave(content).catch(() => {})}
        >
          mock-save-current
        </button>
        <button
          type="button"
          onClick={() => void onSave('newer-content').catch(() => {})}
        >
          mock-save-new
        </button>
        <button type="button" onClick={() => onDraftChange?.('unsent Y')}>
          mock-draft-new
        </button>
      </div>
    )
  },
}))

vi.mock('./FrontmatterDisplay.js', () => ({
  default: ({ frontmatter }: { frontmatter: Record<string, unknown> }) => (
    <div data-testid="frontmatter-display">
      {frontmatter.tags
        ? `tags: ${(frontmatter.tags as string[]).join(',')}`
        : null}
    </div>
  ),
}))

import NoteContentView from './NoteContentView.js'
import * as frontmatter from './frontmatter.js'
import { NoteStore } from './note-store-fixture.js'

const mockWorldState = {
  value: null,
  loading: false,
  error: null,
  retry: vi.fn(),
}

type ViewProps = Partial<Parameters<typeof NoteContentView>[0]>

// openStore gives the view a source that holds files.
function openStore(files: Record<string, string>) {
  const store = new NoteStore(files)
  access.current = {
    value: store.root,
    loading: false,
    error: null,
    retry: vi.fn(),
  }
  return store
}

// noteView is the view of one note of the store.
function noteView(props: ViewProps = {}) {
  return (
    <NoteContentView
      worldState={mockWorldState as never}
      sourceRef="obj-key/-/docs"
      noteName="note.md"
      editing={false}
      onToggleEdit={vi.fn()}
      {...props}
    />
  )
}

// openFormatted renders a note and waits for its formatted editor.
async function openFormatted(props: ViewProps = {}) {
  const view = render(noteView(props))
  return { ...view, editor: await screen.findByTestId('lexical-editor') }
}

// openSource renders a note and waits for its source editor.
async function openSource(props: ViewProps = {}) {
  const view = render(noteView({ editing: true, ...props }))
  const input = await screen.findByLabelText<HTMLTextAreaElement>('Note source')
  return { ...view, input }
}

// holdUploads keeps each upload waiting until its release is called.
function holdUploads(store: NoteStore) {
  const releases: Array<() => void> = []
  store.beforeCommit = () =>
    new Promise<void>((resolve) => {
      releases.push(resolve)
    })
  return releases
}

// failOnce fails the store's next upload.
function failOnce(store: NoteStore, message: string) {
  store.beforeCommit = async () => {
    store.beforeCommit = async () => {}
    throw new Error(message)
  }
}

// settle lets every pending completion render.
async function settle() {
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 20))
  })
}

describe('NoteContentView', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
    vi.restoreAllMocks()
    mockEditorRender.mockReset()
  })

  it.each([
    ['metadata', 'path', 'first/-/docs', 'other.md'],
    ['editor', 'path', 'first/-/docs', 'other.md'],
    ['metadata', 'source', 'second/-/docs', 'note.md'],
    ['editor', 'source', 'second/-/docs', 'note.md'],
  ])(
    'contains a %s parse failure and recovers after changing %s',
    async (failurePoint, _selection, nextSource, nextNote) => {
      // Fail either metadata parsing or editor initialization for the selected file.
      const parserError = new Error('synthetic parser failure')
      const consoleError = vi
        .spyOn(console, 'error')
        .mockImplementation(() => {})
      const splitMetadata = vi.spyOn(frontmatter, 'parseNote')
      if (failurePoint === 'metadata') {
        splitMetadata.mockImplementation(() => {
          throw parserError
        })
      } else {
        mockEditorRender.mockImplementation(() => {
          throw parserError
        })
      }
      openStore({ 'docs/note.md': '# Note', 'docs/other.md': '# Other' })

      // The failed note retains its title and leaves notebook controls mounted.
      const view = (sourceRef: string, noteName = 'note.md') => (
        <>
          <nav aria-label="Notebook">
            <button type="button">Other note</button>
          </nav>
          <NoteContentView
            worldState={mockWorldState as never}
            sourceRef={sourceRef}
            noteName={noteName}
            editing={false}
            onToggleEdit={vi.fn()}
          />
        </>
      )
      const { rerender } = render(view('first/-/docs'))
      expect((await screen.findByRole('alert')).textContent).toBe(
        'Could not open this note. Select another note.',
      )
      expect(screen.getByRole('navigation', { name: 'Notebook' })).toBeDefined()
      expect(screen.getByRole('button', { name: 'Other note' })).toBeDefined()
      expect(screen.getByText('note')).toBeDefined()
      expect(screen.queryByText(parserError.message)).toBeNull()
      expect(consoleError).toHaveBeenCalled()

      // A different file or source starts with a fresh error boundary.
      splitMetadata.mockRestore()
      mockEditorRender.mockReset()
      rerender(view(nextSource, nextNote))
      await screen.findByTestId('lexical-editor')
      expect(screen.queryByRole('alert')).toBeNull()
    },
  )

  it('shows "Select a note to view" when noteName is empty', () => {
    openStore({})
    render(noteView({ noteName: '' }))
    expect(screen.getByText('Select a note to view')).toBeDefined()
  })

  it('shows loading state while the source opens', () => {
    access.current = { value: null, loading: true, error: null, retry: vi.fn() }
    render(noteView())
    expect(screen.getByText('Loading the note')).toBeDefined()
  })

  it('retries a failed note read', async () => {
    // Open a note that the store does not hold yet.
    const store = openStore({ 'docs/other.md': 'other' })
    render(noteView())
    expect(await screen.findByText('Failed to load note')).toBeDefined()
    expect(screen.getByText('note.md was not found')).toBeDefined()

    // Read it again once it exists.
    store.write('docs/note.md', 'arrived')
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    const editor = await screen.findByTestId('lexical-editor')
    expect(editor.getAttribute('data-content')).toBe('arrived')
  })

  it('renders LexicalEditor in WYSIWYG mode (default)', async () => {
    // Open a Markdown note without metadata and check its editor content.
    const content = '# Hello World\n\nSome content here.'
    openStore({ 'docs/hello.md': content })
    const { editor } = await openFormatted({ noteName: 'hello.md' })
    expect(editor.getAttribute('data-content')).toBe(content)
    expect(editor.getAttribute('data-format')).toBe('markdown')

    // The title should omit the .md extension.
    expect(screen.getByText('hello')).toBeDefined()

    // Show the Source button in WYSIWYG mode.
    expect(screen.getByText('Source')).toBeDefined()
  })

  it('renders frontmatter display for notes with frontmatter', async () => {
    openStore({
      'docs/note.md': '---\ntags: [alpha, beta]\n---\n\n# Note\n\nBody text.',
    })
    await openFormatted()
    const fm = screen.getByTestId('frontmatter-display')
    expect(fm.textContent).toContain('alpha,beta')
  })

  it('renders textarea in source mode', async () => {
    openStore({ 'docs/note.md': 'Editable text' })
    const { input } = await openSource()
    expect(input.value).toBe('Editable text')

    // Show the WYSIWYG button in source mode.
    expect(screen.getByText('WYSIWYG')).toBeDefined()
  })

  it.each([
    ['Source', false],
    ['WYSIWYG', true],
  ])('calls onToggleEdit when %s is clicked', async (label, editing) => {
    openStore({ 'docs/note.md': 'content' })
    const onToggleEdit = vi.fn()
    render(noteView({ editing, onToggleEdit }))
    fireEvent.click(await screen.findByText(label))
    await waitFor(() => expect(onToggleEdit).toHaveBeenCalledOnce())
  })

  it('waits for source content to save before leaving source mode', async () => {
    // Open source mode over a store that holds the write.
    const store = openStore({ 'docs/note.md': 'original' })
    const releases = holdUploads(store)
    const onToggleEdit = vi.fn()
    const { input } = await openSource({ onToggleEdit })

    // Change the source and request formatted mode.
    fireEvent.change(input, { target: { value: 'updated' } })
    fireEvent.click(screen.getByText('WYSIWYG'))

    // Keep the editor in source mode while the write remains pending.
    await waitFor(() => expect(releases).toHaveLength(1))
    expect(store.uploads[0].text).toBe('updated')
    expect(onToggleEdit).not.toHaveBeenCalled()

    // Complete the write and allow the mode switch.
    releases[0]()
    await waitFor(() => expect(onToggleEdit).toHaveBeenCalledOnce())
    expect(store.read('docs/note.md')).toBe('updated')
  })

  it('does not duplicate source saves when the WYSIWYG button blurs the editor', async () => {
    const store = openStore({ 'docs/note.md': 'original' })
    const { input } = await openSource()

    // Reproduce the pointer, blur and click sequence for the mode switch.
    const toggle = screen.getByText('WYSIWYG')
    fireEvent.change(input, { target: { value: 'updated' } })
    fireEvent.pointerDown(toggle)
    fireEvent.blur(input)
    fireEvent.click(toggle)

    // Require one write for that switch.
    await screen.findByText('Saved')
    expect(store.uploads).toHaveLength(1)
  })

  it('updates textarea content on change in source mode', async () => {
    openStore({ 'docs/note.md': 'original' })
    const { input } = await openSource()
    fireEvent.change(input, { target: { value: 'modified' } })
    expect(input.value).toBe('modified')
  })

  it('carries a formatted draft into source mode', async () => {
    // Draft in the formatted editor, then switch before the draft is saved.
    openStore({ 'docs/note.md': 'original' })
    const view = await openFormatted()
    fireEvent.click(screen.getByText('mock-draft-new'))
    view.rerender(noteView({ editing: true }))
    const input = screen.getByLabelText<HTMLTextAreaElement>('Note source')
    expect(input.value).toBe('unsent Y')
  })

  it('reports durable WYSIWYG completion and retries the retained draft', async () => {
    // Save the edit over a store that fails its first write.
    const store = openStore({ 'docs/note.md': 'original' })
    failOnce(store, 'disk full')
    await openFormatted()
    fireEvent.click(screen.getByText('mock-save'))
    await waitFor(() =>
      expect(screen.getByRole('alert').textContent).toContain(
        'Failed to save note: disk full',
      ),
    )
    expect(store.read('docs/note.md')).toBe('original')

    // Retry the retained edit and show its pending state.
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(screen.getByRole('status').textContent).toBe('Saving…')

    // Require a complete retry before showing Saved.
    await screen.findByText('Saved')
    expect(store.uploads).toHaveLength(2)
    expect(store.read('docs/note.md')).toBe('saved-content')
  })

  it('serializes a newer WYSIWYG edit behind a pending write', async () => {
    // Submit two edits while the first write is pending.
    const store = openStore({ 'docs/note.md': 'original' })
    const releases = holdUploads(store)
    const { editor } = await openFormatted()
    const initialKey = editor.getAttribute('data-composer-key')
    fireEvent.click(screen.getByText('mock-save'))
    fireEvent.click(screen.getByText('mock-save-new'))
    await waitFor(() => expect(releases).toHaveLength(1))

    // Complete the first write and require the newer bytes to save next.
    releases[0]()
    await waitFor(() => expect(releases).toHaveLength(2))
    releases[1]()
    await screen.findByText('Saved')
    expect(store.uploads.map((u) => u.text)).toEqual([
      'saved-content',
      'newer-content',
    ])

    // Require the existing editor instance to survive both completions.
    expect(
      screen.getByTestId('lexical-editor').getAttribute('data-composer-key'),
    ).toBe(initialKey)
  })

  it('does not publish pending completion after unmount', async () => {
    // Close the view while its write is pending.
    const store = openStore({ 'docs/note.md': 'original' })
    const releases = holdUploads(store)
    const onContentSaved = vi.fn()
    const view = await openFormatted({ onContentSaved })
    fireEvent.click(screen.getByText('mock-save'))
    await waitFor(() => expect(releases).toHaveLength(1))
    view.unmount()

    // The write still lands, and the closed view stays quiet.
    releases[0]()
    await waitFor(() =>
      expect(store.read('docs/note.md')).toBe('saved-content'),
    )
    await settle()
    expect(onContentSaved).not.toHaveBeenCalled()
  })

  it('isolates source and equal-content editor state by note path', async () => {
    // Draft in one of two notes with identical saved content.
    openStore({ 'docs/a.md': 'equal content', 'docs/b.md': 'equal content' })
    const { input, rerender } = await openSource({ noteName: 'a.md' })
    fireEvent.change(input, { target: { value: 'A draft' } })

    // Switch paths and require the new note to discard the old source draft.
    rerender(noteView({ noteName: 'b.md', editing: true }))
    const next =
      await screen.findByLabelText<HTMLTextAreaElement>('Note source')
    expect(next.value).toBe('equal content')
  })

  it('retries the newest source draft after a failed write', async () => {
    // Submit the first source draft and wait for its failure.
    const store = openStore({ 'docs/note.md': 'original' })
    failOnce(store, 'disk full')
    const onContentSaved = vi.fn()
    const { input } = await openSource({ onContentSaved })
    fireEvent.change(input, { target: { value: 'failed draft' } })
    fireEvent.blur(input)
    await screen.findByRole('alert')
    expect(onContentSaved).not.toHaveBeenCalled()

    // Change the failed draft before retrying and require the newest bytes.
    fireEvent.change(input, { target: { value: 'newest draft' } })
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await screen.findByText('Saved')
    expect(store.read('docs/note.md')).toBe('newest draft')
    expect(onContentSaved).toHaveBeenCalledOnce()
  })

  it('keeps unsent source Y when Retry X resolves', async () => {
    // Submit X, retry it and type Y before the retry completes.
    const store = openStore({ 'docs/note.md': 'original' })
    failOnce(store, 'disk full')
    const { input } = await openSource()
    fireEvent.change(input, { target: { value: 'X' } })
    fireEvent.blur(input)
    await screen.findByRole('alert')
    const releases = holdUploads(store)
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await waitFor(() => expect(releases).toHaveLength(1))
    fireEvent.change(input, { target: { value: 'Y' } })
    releases[0]()

    // Require the newer unsent draft to survive the older retry.
    await waitFor(() => expect(store.read('docs/note.md')).toBe('X'))
    await settle()
    expect(screen.queryByText('Saving…')).toBeNull()
    expect(screen.queryByText('Saved')).toBeNull()
    expect(input.value).toBe('Y')
  })

  it('keeps source Y and stays in source mode when toggle save X resolves', async () => {
    // Request a switch for X, then type Y while X is still saving.
    const store = openStore({ 'docs/note.md': 'original' })
    const releases = holdUploads(store)
    const onToggleEdit = vi.fn()
    const { input } = await openSource({ onToggleEdit })
    fireEvent.change(input, { target: { value: 'X' } })
    fireEvent.click(screen.getByText('WYSIWYG'))
    await waitFor(() => expect(releases).toHaveLength(1))
    fireEvent.change(input, { target: { value: 'Y' } })
    releases[0]()

    // Keep the newer source draft and withhold the stale mode switch.
    await waitFor(() => expect(store.read('docs/note.md')).toBe('X'))
    await settle()
    expect(screen.queryByText('Saving…')).toBeNull()
    expect(screen.queryByText('Saved')).toBeNull()
    expect(onToggleEdit).not.toHaveBeenCalled()
    expect(input.value).toBe('Y')
  })

  it('keeps Saved across an editor update that exports identical text', async () => {
    // Save one edit and wait for durable completion.
    const store = openStore({ 'docs/note.md': 'original' })
    await openFormatted()
    fireEvent.click(screen.getByText('mock-save'))
    await screen.findByText('Saved')

    // An editor update that re-exports the saved text (mount, mode toggle)
    // is not an edit and must leave the completed save visible.
    fireEvent.click(screen.getByText('mock-save-current'))
    await settle()
    expect(screen.getByRole('status').textContent).toBe('Saved')
    expect(store.uploads).toHaveLength(1)
  })

  it('does not announce Saved for X after unsent WYSIWYG Y drafts', async () => {
    // Save X, then retain unsent Y before X completes.
    const store = openStore({ 'docs/note.md': 'original' })
    const releases = holdUploads(store)
    await openFormatted()
    fireEvent.click(screen.getByText('mock-save'))
    await waitFor(() => expect(releases).toHaveLength(1))
    fireEvent.click(screen.getByText('mock-draft-new'))
    releases[0]()
    await waitFor(() =>
      expect(store.read('docs/note.md')).toBe('saved-content'),
    )
    await settle()
    expect(screen.queryByText('Saving…')).toBeNull()
    expect(screen.queryByText('Saved')).toBeNull()
  })

  it('keeps note B clean when note A completes writing after the switch', async () => {
    // Switch notes while A's write is still in flight.
    const store = openStore({ 'docs/a.md': 'original', 'docs/b.md': 'other' })
    const releases = holdUploads(store)
    const onContentSaved = vi.fn()
    const view = await openFormatted({ noteName: 'a.md', onContentSaved })
    fireEvent.click(screen.getByText('mock-save'))
    await waitFor(() => expect(releases).toHaveLength(1))
    view.rerender(noteView({ noteName: 'b.md', onContentSaved }))
    const editor = await screen.findByTestId('lexical-editor')

    // Complete A after B has mounted.
    releases[0]()
    await waitFor(() => expect(store.read('docs/a.md')).toBe('saved-content'))
    await settle()

    // A's completion must not publish through B's view.
    expect(screen.queryByRole('status')).toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
    expect(onContentSaved).not.toHaveBeenCalled()

    // B's own content and editor stay intact.
    expect(editor.getAttribute('data-content')).toBe('other')
    expect(editor.getAttribute('data-composer-key')).toBe('docs/b.md:markdown')
    expect(store.read('docs/b.md')).toBe('other')
  })
})
