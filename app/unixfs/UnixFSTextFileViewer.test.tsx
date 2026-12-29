import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { FSHandle } from '@s4wave/sdk/unixfs/handle.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { atom, StateNamespaceProvider } from '@s4wave/web/state/persist.js'
import { CodeEditorSection } from '@s4wave/app/session/dashboard/CodeEditorSection.js'
import { UnixFSTextFileViewer } from './UnixFSTextFileViewer.js'

vi.mock('@s4wave/web/ui/toast.js', () => ({
  toast: { error: vi.fn(), info: vi.fn() },
}))

// handles contains handles.file, the file handle the mocked hook returns.
// Replacing handles.file makes the viewer read the file again, as a new
// handle does. handles.disk is what a new lookup under the root reads: the
// committed file, or a failure, at handles.diskVersion when set and otherwise
// at the disk text's version.
const handles = vi.hoisted(() => ({
  file: {
    readAt: (() => {}) as (...args: unknown[]) => unknown,
  },
  disk: 'original' as string | Error,
  diskVersion: null as Uint8Array | null,
}))

vi.mock('@s4wave/web/hooks/useUnixFSHandle.js', () => ({
  unixFSHandleTextContentMaxBytes: 4 * 1024 * 1024,
  useUnixFSHandle: () => ({
    value: handles.file,
    loading: false,
    error: null,
    retry: vi.fn(),
  }),
}))

// versionOf is the version a read of text reports: each text has its own
// version.
function versionOf(text: string): Uint8Array {
  return new TextEncoder().encode('v:' + text)
}

// readOf is the file handle's read of text, whole unless eof is false.
function readOf(text: string, eof = true) {
  const data = new TextEncoder().encode(text)
  return { data, eof, version: versionOf(text) }
}

// readsText makes the file handle read the text, whole unless eof is false.
function readsText(text: string, eof = true) {
  handles.file = {
    readAt: vi.fn().mockResolvedValue(readOf(text, eof)),
  }
}

// diskHolds makes a new lookup under the root read text, while the file's
// own handle still reads what it did, as after a commit through the root.
function diskHolds(text: string | Error) {
  handles.disk = text
}

// uploadedBytes returns the bytes an upload call sent for its one file.
async function uploadedBytes(upload: ReturnType<typeof vi.fn>, call: number) {
  const entries = upload.mock.calls[call][0] as { stream: ReadableStream }[]
  return new Uint8Array(await new Response(entries[0].stream).arrayBuffer())
}

// writtenAt is the result of an upload the store committed, at the version
// of text.
function writtenAt(text: string) {
  return {
    kind: 'written',
    bytesWritten: 1n,
    filesWritten: 1n,
    directoriesWritten: 0n,
    versions: [{ path: 'notes.md', version: versionOf(text) }],
  }
}

// expectOf returns the expectation an upload call sent for its one file.
function expectOf(upload: ReturnType<typeof vi.fn>, call: number) {
  const entries = upload.mock.calls[call][0] as { expect: unknown }[]
  return entries[0].expect
}

// entryOf returns the one file entry an upload call sent.
function entryOf(upload: ReturnType<typeof vi.fn>, call: number) {
  return (upload.mock.calls[call][0] as Record<string, unknown>[])[0]
}

// readFails makes the next read of the file fail.
function readFails(message: string) {
  handles.file = {
    readAt: vi.fn().mockRejectedValue(new Error(message)),
  }
}

// lookupPath opens a handle on the committed root that reads handles.disk.
function lookupPath() {
  const disk = handles.disk
  const version = handles.diskVersion
  const readAt = () =>
    disk instanceof Error
      ? Promise.reject(disk)
      : Promise.resolve({
          ...readOf(disk),
          version: version ?? versionOf(disk),
        })
  return Promise.resolve({ handle: { readAt, release: () => {} } })
}

// rootOf is a root handle with fields. A hold of the root is the handle
// itself, whose release counts the holds released.
function rootOf(fields: Record<string, unknown>): FSHandle {
  const root = { ...fields, released: false, release: vi.fn() }
  return { ...root, hold: () => root } as unknown as FSHandle
}

function rootResource(
  uploadTree = vi.fn().mockResolvedValue(writtenAt('saved')),
) {
  return {
    value: rootOf({ uploadTree, lookupPath }),
    loading: false,
    error: null,
    retry: vi.fn(),
  }
}

// draftText returns the rendered text lines of the active draft CodeView.
function draftText(): string {
  const input = screen.getByRole('textbox', { name: 'File contents' })
  const root = input.closest('.cv')
  const rows = root?.querySelectorAll('.cv-text .cv-row') ?? []
  return Array.from(rows)
    .map((row) => row.textContent ?? '')
    .join('\n')
}

// typeInto selects all text in the active CodeView draft and replaces it via beforeinput.
function typeInto(text: string) {
  const input = screen.getByRole('textbox', { name: 'File contents' })
  input.focus()
  fireEvent.keyDown(input, { key: 'a', metaKey: true })
  act(() => {
    input.dispatchEvent(
      new InputEvent('beforeinput', {
        bubbles: true,
        cancelable: true,
        inputType: 'insertText',
        data: text,
      }),
    )
  })
}

// appendInto appends text at the end of the active CodeView draft via beforeinput.
function appendInto(text: string) {
  const input = screen.getByRole('textbox', { name: 'File contents' })
  input.focus()
  fireEvent.keyDown(input, { key: 'ArrowDown', metaKey: true })
  act(() => {
    input.dispatchEvent(
      new InputEvent('beforeinput', {
        bubbles: true,
        cancelable: true,
        inputType: 'insertText',
        data: text,
      }),
    )
  })
}

afterEach(() => {
  handles.disk = 'original'
  handles.diskVersion = null
  cleanup()
  vi.clearAllMocks()
})

describe('UnixFS text editing', () => {
  it('decides a save sent before the viewer closed, holding its root until then', async () => {
    for (const outcome of ['written', 'refused'] as const) {
      // Send a save the Space holds while it opens, then close the viewer.
      readsText('original')
      let decide: (result: Promise<unknown>) => void = () => {}
      const upload = vi.fn(() => new Promise((resolve) => (decide = resolve)))
      const root = rootResource(upload)
      const view = render(
        <UnixFSTextFileViewer rootHandle={root} path="/notes.md" />,
      )
      fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
      typeInto('held')
      fireEvent.click(screen.getByRole('button', { name: 'Save' }))
      await waitFor(() => expect(upload).toHaveBeenCalledTimes(1))
      view.unmount()

      // The save still runs on the held root, which is released only once
      // the Space decides it.
      const release = root.value.release as ReturnType<typeof vi.fn>
      expect(release).not.toHaveBeenCalled()
      decide(
        outcome === 'written'
          ? Promise.resolve(writtenAt('held'))
          : Promise.reject(
              new Error(
                'the Space is catching up and is read only until it does',
              ),
            ),
      )
      await waitFor(() => expect(release).toHaveBeenCalledTimes(1))

      // A refusal the closed viewer missed shows in a toast, but a landed save
      // shows nothing.
      if (outcome === 'written') {
        expect(toast.error).not.toHaveBeenCalled()
      } else {
        expect(toast.error).toHaveBeenCalledWith(
          'Your edits to notes.md were not saved.',
        )
      }
      expect(upload).toHaveBeenCalledTimes(1)
      cleanup()
      vi.clearAllMocks()
    }
  })

  it('shows a landed save, keeps the draft through a failed save, and never resaves on reconnect', async () => {
    // The first save lands, but the second save fails.
    readsText('original')
    const upload = vi
      .fn()
      .mockResolvedValueOnce(writtenAt('accepted'))
      .mockRejectedValueOnce(new Error('offline'))
    const root = rootResource(upload)
    const view = render(
      <UnixFSTextFileViewer rootHandle={root} path="/entry.ts" />,
    )

    // A landed save expects the version read, asks for the version it writes
    // and sends no mode, and shows its text.
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    typeInto('accepted')
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await screen.findByText('accepted')
    expect(expectOf(upload, 0)).toEqual({
      kind: 'version',
      version: versionOf('original'),
    })
    expect(entryOf(upload, 0)).toMatchObject({ wantVersion: true })
    expect(entryOf(upload, 0)).not.toHaveProperty('mode')

    // The next Save expects the version the save wrote. The next Save fails
    // and keeps the draft, and Discard edits shows the landed text.
    fireEvent.click(screen.getByRole('button', { name: 'Edit' }))
    typeInto('unsaved')
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(expectOf(upload, 1)).toEqual({
      kind: 'version',
      version: versionOf('accepted'),
    })
    expect((await screen.findByRole('alert')).textContent).toContain('offline')
    await waitFor(() => expect(draftText()).toBe('unsaved'))
    fireEvent.click(screen.getByRole('button', { name: 'Discard edits' }))
    expect(screen.getByText('accepted')).toBeDefined()

    // A reconnected root saves nothing on its own.
    const reconnected = rootResource()
    view.rerender(
      <UnixFSTextFileViewer rootHandle={reconnected} path="/entry.ts" />,
    )
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Edit' })).toBeDefined(),
    )
    expect(reconnected.value.uploadTree).not.toHaveBeenCalled()
    expect(upload).toHaveBeenCalledTimes(2)
  })

  it('offers no Edit on a truncated preview', async () => {
    // A read cut at the limit is a preview.
    readsText('partial content', false)
    render(
      <UnixFSTextFileViewer rootHandle={rootResource()} path="/large.txt" />,
    )

    // It offers no Edit and says why.
    await screen.findByText('partial content')
    expect(screen.queryByRole('button', { name: 'Edit' })).toBeNull()
    expect(
      screen.getByText('This preview is too large to edit here.'),
    ).toBeDefined()
  })

  it('offers no Edit on a read-only file and says why', async () => {
    // A commit's file is read-only.
    readsText('committed')
    render(
      <UnixFSTextFileViewer
        rootHandle={rootResource()}
        path="/README.md"
        readOnly="Read-only: a file in a commit"
      />,
    )

    // It offers no Edit and says why.
    await screen.findByText('committed')
    expect(screen.queryByRole('button', { name: 'Edit' })).toBeNull()
    expect(screen.getByText('Read-only: a file in a commit')).toBeDefined()
  })

  // A failed re-read must keep an open draft visible rather than replace
  // the viewer with the read failure.
  it('keeps a dirty draft in the same textarea when a re-read fails', async () => {
    // Open a dirty draft.
    readsText('original')
    const root = rootResource()
    const view = render(
      <UnixFSTextFileViewer rootHandle={root} path="/notes.md" />,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    typeInto('my edits')
    const textarea = screen.getByRole('textbox', { name: 'File contents' })

    // The file is read again and the read fails.
    readFails('stream closed')
    view.rerender(<UnixFSTextFileViewer rootHandle={root} path="/notes.md" />)

    // One notice shows Retry, and the same textarea keeps the draft.
    const alerts = await screen.findAllByRole('alert')
    expect(alerts).toHaveLength(1)
    expect(alerts[0].textContent).toContain('stream closed')
    expect(screen.getAllByRole('button', { name: 'Retry' })).toHaveLength(1)
    expect(screen.getByRole('textbox', { name: 'File contents' })).toBe(
      textarea,
    )
    await waitFor(() => expect(draftText()).toBe('my edits'))
  })

  it('never offers a plain Save over another writer', async () => {
    // Open a dirty draft.
    readsText('original')
    const upload = vi.fn().mockResolvedValue(writtenAt('mine'))
    const root = rootResource(upload)
    const view = render(
      <UnixFSTextFileViewer rootHandle={root} path="/notes.md" />,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    typeInto('mine')

    // Another writer saves, then the file is read again.
    readsText('theirs')
    view.rerender(<UnixFSTextFileViewer rootHandle={root} path="/notes.md" />)

    // Plain Save leaves and the draft stays.
    await screen.findByText(
      'Another writer saved this file after you began editing.',
    )
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    await waitFor(() => expect(draftText()).toBe('mine'))

    // Show theirs shows the other writer's text, then Back to my edits returns
    // to the draft.
    fireEvent.click(screen.getByRole('button', { name: 'Show theirs' }))
    expect(screen.getByLabelText('Their version').textContent).toBe('theirs')
    fireEvent.click(screen.getByRole('button', { name: 'Back to my edits' }))

    // Save over theirs writes the draft whatever the file holds.
    fireEvent.click(screen.getByRole('button', { name: 'Save over theirs' }))
    await waitFor(() => expect(upload).toHaveBeenCalledTimes(1))
    expect(expectOf(upload, 0)).toEqual({ kind: 'overwrite' })
  })

  it('shows the change when the store refuses a plain Save', async () => {
    // Open a dirty draft, then another writer commits before any read runs.
    readsText('original')
    const upload = vi.fn().mockResolvedValue({
      kind: 'conflict',
      path: 'notes.md',
      version: versionOf('theirs'),
    })
    render(
      <UnixFSTextFileViewer
        rootHandle={rootResource(upload)}
        path="/notes.md"
      />,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    typeInto('mine')
    diskHolds('theirs')

    // The store refuses the write, so the read back shows their version, with
    // Save over theirs, and the draft stays.
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await screen.findByRole('button', { name: 'Save over theirs' })
    expect(upload).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByRole('button', { name: 'Show theirs' }))
    expect(screen.getByLabelText('Their version').textContent).toBe('theirs')
    fireEvent.click(screen.getByRole('button', { name: 'Back to my edits' }))
    await waitFor(() => expect(draftText()).toBe('mine'))
  })

  it('recreates a file another writer removed before a plain Save', async () => {
    // Open a dirty draft, then the file is removed elsewhere, so the store
    // refuses the version with no file at the path.
    readsText('original')
    const upload = vi
      .fn()
      .mockResolvedValueOnce({ kind: 'conflict', path: 'notes.md' })
      .mockResolvedValueOnce(writtenAt('mine'))
    render(
      <UnixFSTextFileViewer
        rootHandle={rootResource(upload)}
        path="/notes.md"
      />,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    typeInto('mine')

    // The same press writes the draft again, only while nothing holds the
    // path.
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await screen.findByText('mine')
    expect(upload).toHaveBeenCalledTimes(2)
    expect(expectOf(upload, 1)).toEqual({ kind: 'missing' })
  })

  it('offers Save over theirs and Read again when the read after a refusal fails', async () => {
    // Open a dirty draft, then the store refuses the save and the read back
    // fails.
    readsText('original')
    const upload = vi.fn().mockResolvedValue({
      kind: 'conflict',
      path: 'notes.md',
      version: versionOf('theirs'),
    })
    render(
      <UnixFSTextFileViewer
        rootHandle={rootResource(upload)}
        path="/notes.md"
      />,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    typeInto('mine')
    diskHolds(new Error('offline'))

    // The save stops unwritten, but the draft stays with Save over theirs, and
    // plain Save is gone.
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await screen.findByText('Could not read their version: offline.')
    expect(
      screen.getByRole('button', { name: 'Save over theirs' }),
    ).toBeDefined()
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    await waitFor(() => expect(draftText()).toBe('mine'))

    // Read again brings their version.
    diskHolds('theirs')
    fireEvent.click(screen.getByRole('button', { name: 'Read again' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Show theirs' }))
    expect(screen.getByLabelText('Their version').textContent).toBe('theirs')
  })

  it('saves next from the version a save wrote, past a read of the one before', async () => {
    // Open a dirty draft, then the save lands.
    readsText('original')
    const upload = vi.fn().mockResolvedValue(writtenAt('mine'))
    const root = rootResource(upload)
    const view = render(
      <UnixFSTextFileViewer rootHandle={root} path="/notes.md" />,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    typeInto('mine')
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await screen.findByText('mine')

    // The file's own handle still reads the version the save replaced, but the
    // saved text stays.
    readsText('original')
    view.rerender(<UnixFSTextFileViewer rootHandle={root} path="/notes.md" />)
    await waitFor(() => expect(handles.file.readAt).toHaveBeenCalled())
    expect(screen.getByText('mine')).toBeDefined()

    // The next Save expects the version the save wrote, with no read between.
    fireEvent.click(screen.getByRole('button', { name: 'Edit' }))
    typeInto('mine again')
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(upload).toHaveBeenCalledTimes(2))
    expect(expectOf(upload, 1)).toEqual({
      kind: 'version',
      version: versionOf('mine'),
    })
  })

  it('says the text did not change when another writer changed only the file', async () => {
    // Open a dirty draft. Another writer changes the file's permissions, so
    // its version moves while its text stays.
    readsText('original')
    const upload = vi
      .fn()
      .mockResolvedValueOnce({
        kind: 'conflict',
        path: 'notes.md',
        version: new Uint8Array([7]),
      })
      .mockResolvedValueOnce(writtenAt('mine'))
    render(
      <UnixFSTextFileViewer
        rootHandle={rootResource(upload)}
        path="/notes.md"
      />,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    typeInto('mine')
    handles.diskVersion = new Uint8Array([7])

    // The refusal reads back the same text: plain Save stays, and the notice
    // says the text did not change.
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await screen.findByText(/changed this file, but not its text/)
    expect(
      screen.queryByRole('button', { name: 'Save over theirs' }),
    ).toBeNull()

    // Save again expects the version read back.
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(upload).toHaveBeenCalledTimes(2))
    expect(expectOf(upload, 1)).toEqual({
      kind: 'version',
      version: new Uint8Array([7]),
    })
  })

  it('keeps the draft when a landed save returns no version', async () => {
    // The store commits the save but returns no version it wrote.
    readsText('original')
    const upload = vi
      .fn()
      .mockResolvedValue({ ...writtenAt('mine'), versions: [] })
    render(
      <UnixFSTextFileViewer
        rootHandle={rootResource(upload)}
        path="/notes.md"
      />,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    typeInto('mine')
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))

    // The save fails with the reason, and the draft stays to save again.
    expect((await screen.findByRole('alert')).textContent).toContain(
      'the save returned no version',
    )
    await waitFor(() => expect(draftText()).toBe('mine'))
  })

  it('shows a save over theirs past their version read back before it', async () => {
    // A plain save is refused, then the read back of their version hangs.
    readsText('original')
    const upload = vi
      .fn()
      .mockResolvedValueOnce({
        kind: 'conflict',
        path: 'notes.md',
        version: versionOf('theirs'),
      })
      .mockResolvedValueOnce(writtenAt('mine'))
    let backSignal: AbortSignal | undefined
    let land: (value: unknown) => void = () => {}
    const root = rootResource(upload)
    root.value = rootOf({
      uploadTree: upload,
      lookupPath: (_path: unknown, signal: AbortSignal) => {
        backSignal = signal
        return Promise.resolve({
          handle: {
            readAt: () => new Promise((resolve) => (land = resolve)),
            release: () => {},
          },
        })
      },
    })
    render(<UnixFSTextFileViewer rootHandle={root} path="/notes.md" />)
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    typeInto('mine')
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await screen.findByText('Reading their version.')

    // Save over theirs lands while the read runs, so the read is aborted.
    fireEvent.click(screen.getByRole('button', { name: 'Save over theirs' }))
    await screen.findByText('mine')
    expect(backSignal?.aborted).toBe(true)

    // Their version arriving late leaves the saved text shown.
    land(readOf('theirs'))
    await Promise.resolve()
    expect(screen.queryByText('theirs')).toBeNull()
    expect(screen.getByText('mine')).toBeDefined()
  })

  it('offers no Edit on a file that is not UTF-8', async () => {
    // A whole file with an invalid byte is a preview.
    handles.file = {
      readAt: vi.fn().mockResolvedValue({
        data: new Uint8Array([0x61, 0xff]),
        eof: true,
        version: versionOf('a\uFFFD'),
      }),
    }
    render(<UnixFSTextFileViewer rootHandle={rootResource()} path="/a.bin" />)

    // It offers no Edit and says why.
    await screen.findByText(
      'This file is not UTF-8 text, so you can’t edit it here.',
    )
    expect(screen.queryByRole('button', { name: 'Edit' })).toBeNull()
  })

  it('saves an edit to a CRLF file with a byte order mark as only that edit', async () => {
    // Edit a file with a byte order mark and CRLF lines by adding one line.
    const file = '\uFEFFfirst\r\nsecond\r\n'
    const saved = file + 'third\r\n'
    readsText(file)
    const upload = vi.fn().mockResolvedValue(writtenAt(saved))
    render(
      <UnixFSTextFileViewer
        rootHandle={rootResource(upload)}
        path="/notes.txt"
      />,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    appendInto('third\n')
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))

    // The upload keeps the mark and the CRLF lines, and the next draft
    // starts from the saved text.
    await waitFor(() => expect(upload).toHaveBeenCalledTimes(1))
    expect(await uploadedBytes(upload, 0)).toEqual(
      new TextEncoder().encode(saved),
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    typeInto('\uFEFFfirst\n')
    await waitFor(() =>
      expect(
        screen
          .getByRole('button', { name: 'Save' })
          .getAttribute('aria-disabled'),
      ).toBeNull(),
    )
  })
})

describe('UnixFSTextFileViewer CodeView integration', () => {
  it('jumps to and marks the requested 1-based line in read mode', async () => {
    readsText('alpha\nbeta\ngamma\ndelta')
    const { container } = render(
      <UnixFSTextFileViewer
        rootHandle={rootResource()}
        path="/example.ts"
        line={3}
      />,
    )

    await waitFor(() => {
      const target = container.querySelector('[data-line="3"]')
      expect(target).not.toBeNull()
      expect(target?.getAttribute('aria-current')).toBe('location')
      expect(target?.textContent).toBe('gamma')
    })
  })

  it('preserves the draft Editor and undo history across Show theirs and Back to my edits', async () => {
    readsText('original')
    const root = rootResource()
    const view = render(
      <UnixFSTextFileViewer rootHandle={root} path="/notes.md" />,
    )

    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    const input = screen.getByRole('textbox', { name: 'File contents' })
    typeInto('mine')
    await waitFor(() => expect(draftText()).toBe('mine'))

    // Another writer saves while editing.
    readsText('theirs')
    view.rerender(<UnixFSTextFileViewer rootHandle={root} path="/notes.md" />)
    await screen.findByText(
      'Another writer saved this file after you began editing.',
    )

    // Toggle Show theirs, then Back to my edits: same input node and undo stack survive.
    fireEvent.click(screen.getByRole('button', { name: 'Show theirs' }))
    expect(screen.getByLabelText('Their version').textContent).toBe('theirs')
    fireEvent.click(screen.getByRole('button', { name: 'Back to my edits' }))
    expect(screen.getByRole('textbox', { name: 'File contents' })).toBe(input)
    await waitFor(() => expect(draftText()).toBe('mine'))

    // Undo restores the original content and clears dirty state.
    fireEvent.keyDown(input, { key: 'z', metaKey: true })
    await waitFor(() => expect(draftText()).toBe('original'))
    expect(
      screen.queryByRole('button', { name: 'Save over theirs' }),
    ).toBeNull()
    expect(screen.getByRole('button', { name: 'Done' })).toBeDefined()
  })

  it('opens in-viewer Cmd/Ctrl+F search, steps matches, and closes on Escape', async () => {
    readsText('first match\nmiddle line\nsecond match')
    render(
      <UnixFSTextFileViewer rootHandle={rootResource()} path="/search.ts" />,
    )

    const input = await screen.findByRole('textbox', { name: 'File contents' })
    fireEvent.keyDown(input, { key: 'f', ctrlKey: true })

    const findBox = await screen.findByRole('searchbox', {
      name: 'Find in file',
    })
    fireEvent.change(findBox, { target: { value: 'match' } })
    await screen.findByText('1 of 2')

    fireEvent.click(screen.getByRole('button', { name: 'Next match' }))
    await screen.findByText('2 of 2')

    fireEvent.keyDown(findBox, { key: 'Escape' })
    await waitFor(() =>
      expect(
        screen.queryByRole('searchbox', { name: 'Find in file' }),
      ).toBeNull(),
    )
  })

  it('starts with Vim mode off and lazy-loads Vim only when the account setting turns on', async () => {
    const stateRoot = atom<Record<string, unknown>>({})
    readsText('alpha\nbeta')
    const view = render(
      <StateNamespaceProvider rootAtom={stateRoot}>
        <UnixFSTextFileViewer rootHandle={rootResource()} path="/main.ts" />
      </StateNamespaceProvider>,
    )

    await screen.findByText('alpha')
    expect(screen.queryByTestId('code-vim-mode')).toBeNull()

    // Turning on the account preference lazy-loads @s4wave/code/vim and shows NORMAL mode.
    stateRoot.set({ session: { 'code-editor': { vimMode: true } } })
    view.rerender(
      <StateNamespaceProvider rootAtom={stateRoot}>
        <UnixFSTextFileViewer rootHandle={rootResource()} path="/main.ts" />
      </StateNamespaceProvider>,
    )

    await waitFor(() =>
      expect(screen.getByTestId('code-vim-mode').textContent).toContain(
        'NORMAL',
      ),
    )

    // Entering Edit and pressing i switches to INSERT mode and updates the ViewerBar badge.
    fireEvent.click(screen.getByRole('button', { name: 'Edit' }))
    const input = screen.getByRole('textbox', { name: 'File contents' })
    await waitFor(() =>
      expect(screen.getByTestId('code-vim-mode').textContent).toContain(
        'NORMAL',
      ),
    )
    fireEvent.keyDown(input, { key: 'i' })
    await waitFor(() =>
      expect(screen.getByTestId('code-vim-mode').textContent).toContain(
        'INSERT',
      ),
    )
    fireEvent.keyDown(input, { key: 'Escape' })
    await waitFor(() =>
      expect(screen.getByTestId('code-vim-mode').textContent).toContain(
        'NORMAL',
      ),
    )
  })

  it('scopes Spacemacs spectrum styling strictly to the code surface', async () => {
    readsText('const x = 1')
    const { container } = render(
      <UnixFSTextFileViewer rootHandle={rootResource()} path="/scoped.ts" />,
    )

    await waitFor(() =>
      expect(container.querySelector('.cv-text')?.textContent).toBe(
        'const x = 1',
      ),
    )
    expect(container.querySelectorAll('.cv-row i').length).toBeGreaterThan(0)
    const codeRoot = container.querySelector('.cv') as HTMLElement | null
    expect(codeRoot).not.toBeNull()
    expect(codeRoot?.classList.contains('cv-wrap')).toBe(true)
    expect(codeRoot?.style.getPropertyValue('--cv-background')).toBe('#222222')
    const header = container.querySelector('header')
    expect(header?.style.getPropertyValue('--cv-background') ?? '').toBe('')
  })

  it('commits IME composition cleanly without double-firing through KeyDispatcher', async () => {
    readsText('hello')
    render(<UnixFSTextFileViewer rootHandle={rootResource()} path="/ime.txt" />)

    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    const input = screen.getByRole('textbox', { name: 'File contents' })
    act(() => {
      input.dispatchEvent(
        new CompositionEvent('compositionstart', { bubbles: true }),
      )
      fireEvent.keyDown(input, { key: 'Enter', isComposing: true })
      const end = new CompositionEvent('compositionend', {
        bubbles: true,
        data: '世界',
      })
      if (!end.data) Object.defineProperty(end, 'data', { value: '世界' })
      input.dispatchEvent(end)
    })

    await waitFor(() => expect(draftText()).toBe('世界hello'))
  })

  it('syncs the account CodeEditorSection Vim toggle with the viewer and keeps edits intact', async () => {
    const stateRoot = atom<Record<string, unknown>>({})
    readsText('hello')
    render(
      <StateNamespaceProvider rootAtom={stateRoot}>
        <CodeEditorSection />
        <UnixFSTextFileViewer rootHandle={rootResource()} path="/app.ts" />
      </StateNamespaceProvider>,
    )

    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    typeInto('draft text')
    await waitFor(() => expect(draftText()).toBe('draft text'))
    expect(screen.queryByTestId('code-vim-mode')).toBeNull()

    // Toggle Vim on from the account settings section without losing the draft.
    fireEvent.click(
      screen.getByRole('button', { name: 'Turn on Vim keybindings' }),
    )
    await waitFor(() =>
      expect(screen.getByTestId('code-vim-mode').textContent).toContain(
        'NORMAL',
      ),
    )
    await waitFor(() => expect(draftText()).toBe('draft text'))

    // Toggle Vim back off and confirm the mode badge disappears while edits remain.
    fireEvent.click(
      screen.getByRole('button', { name: 'Turn off Vim keybindings' }),
    )
    await waitFor(() =>
      expect(screen.queryByTestId('code-vim-mode')).toBeNull(),
    )
    await waitFor(() => expect(draftText()).toBe('draft text'))
  })

  it('does not re-render React on steady-state keystrokes after the first dirty transition', async () => {
    let barRenders = 0
    readsText('hello')
    render(
      <UnixFSTextFileViewer
        rootHandle={rootResource()}
        path="/fast.ts"
        renderBar={(presses) => {
          barRenders++
          return <div>{presses}</div>
        }}
      />,
    )

    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    const input = screen.getByRole('textbox', { name: 'File contents' })
    // First edit transitions clean -> dirty (triggers one render for Save button).
    act(() => {
      input.dispatchEvent(
        new InputEvent('beforeinput', {
          bubbles: true,
          cancelable: true,
          inputType: 'insertText',
          data: 'a',
        }),
      )
    })
    const rendersAfterFirstEdit = barRenders

    // Subsequent edits keep dirty === true and trigger zero React re-renders.
    for (const ch of ['b', 'c', 'd', 'e', 'f']) {
      act(() => {
        input.dispatchEvent(
          new InputEvent('beforeinput', {
            bubbles: true,
            cancelable: true,
            inputType: 'insertText',
            data: ch,
          }),
        )
      })
    }
    expect(barRenders).toBe(rendersAfterFirstEdit)
    await waitFor(() => expect(draftText()).toBe('abcdefhello'))
  })

  it('restores Save and dirty state when redoing after undoing back to clean', async () => {
    readsText('original')
    const upload = vi.fn().mockResolvedValue(writtenAt('mine'))
    render(
      <UnixFSTextFileViewer
        rootHandle={rootResource(upload)}
        path="/redo.txt"
      />,
    )

    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    const input = screen.getByRole('textbox', { name: 'File contents' })
    typeInto('mine')
    expect(screen.getByRole('button', { name: 'Save' })).toBeDefined()

    // Undo back to clean: Save disappears and Done shows.
    act(() => {
      fireEvent.keyDown(input, { key: 'z', metaKey: true })
    })
    await waitFor(() => expect(draftText()).toBe('original'))
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    expect(screen.getByRole('button', { name: 'Done' })).toBeDefined()

    // Redo: Save reappears immediately and writes the redone text.
    act(() => {
      fireEvent.keyDown(input, { key: 'z', metaKey: true, shiftKey: true })
    })
    await waitFor(() => expect(draftText()).toBe('mine'))
    fireEvent.click(await screen.findByRole('button', { name: 'Save' }))
    await waitFor(() => expect(upload).toHaveBeenCalledTimes(1))
    expect(await uploadedBytes(upload, 0)).toEqual(
      new TextEncoder().encode('mine'),
    )
  })

  it('commits an open Vim insert transaction before toggling Vim off so plain Undo stays in order', async () => {
    const stateRoot = atom<Record<string, unknown>>({
      session: { 'code-editor': { vimMode: true } },
    })
    readsText('base')
    render(
      <StateNamespaceProvider rootAtom={stateRoot}>
        <CodeEditorSection />
        <UnixFSTextFileViewer rootHandle={rootResource()} path="/vim-swap.ts" />
      </StateNamespaceProvider>,
    )

    fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    const input = screen.getByRole('textbox', { name: 'File contents' })
    await waitFor(() =>
      expect(screen.getByTestId('code-vim-mode').textContent).toContain(
        'NORMAL',
      ),
    )

    // Enter Vim INSERT mode (opens doc.open) and type without pressing Escape.
    fireEvent.keyDown(input, { key: 'i' })
    await waitFor(() =>
      expect(screen.getByTestId('code-vim-mode').textContent).toContain(
        'INSERT',
      ),
    )
    act(() => {
      input.dispatchEvent(
        new InputEvent('beforeinput', {
          bubbles: true,
          cancelable: true,
          inputType: 'insertText',
          data: 'vim ',
        }),
      )
    })
    await waitFor(() => expect(draftText()).toBe('vim base'))

    // Toggle Vim off while still in INSERT mode, then edit with PlainKeymap.
    fireEvent.click(
      screen.getByRole('button', { name: 'Turn off Vim keybindings' }),
    )
    await waitFor(() =>
      expect(screen.queryByTestId('code-vim-mode')).toBeNull(),
    )
    act(() => {
      input.dispatchEvent(
        new InputEvent('beforeinput', {
          bubbles: true,
          cancelable: true,
          inputType: 'insertText',
          data: 'plain ',
        }),
      )
    })
    await waitFor(() => expect(draftText()).toBe('vim plain base'))

    // Undo removes the plain edit first, then the committed Vim insert, in exact reverse order.
    act(() => {
      fireEvent.keyDown(input, { key: 'z', metaKey: true })
    })
    await waitFor(() => expect(draftText()).toBe('vim base'))

    act(() => {
      fireEvent.keyDown(input, { key: 'z', metaKey: true })
    })
    await waitFor(() => expect(draftText()).toBe('base'))
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
  })
})
