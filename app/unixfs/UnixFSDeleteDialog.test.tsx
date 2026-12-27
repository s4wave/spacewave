import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { FileEntry } from '@s4wave/web/editors/file-browser/types.js'

import { UnixFSDeleteDialog } from './UnixFSDeleteDialog.js'

const file = (name: string): FileEntry => ({ id: name, name, isDir: false })
const folder = (name: string): FileEntry => ({ id: name, name, isDir: true })

function renderDelete(targets: FileEntry[]) {
  const onCancel = vi.fn()
  const onConfirm = vi.fn(() => Promise.resolve())
  render(
    <UnixFSDeleteDialog
      targets={targets}
      onCancel={onCancel}
      onConfirm={onConfirm}
    />,
  )
  return { onCancel, onConfirm }
}

describe('UnixFSDeleteDialog', () => {
  afterEach(cleanup)

  it('names one file and deletes it on Delete alone', () => {
    const { onCancel, onConfirm } = renderDelete([file('report.pdf')])
    expect(
      screen.getByRole('dialog', { name: 'Delete report.pdf?' }),
    ).toBeDefined()
    expect(screen.queryByText(/also delete/)).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(onCancel).toHaveBeenCalledOnce()
    expect(onConfirm).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    expect(onConfirm).toHaveBeenCalledOnce()
  })

  it('counts several and warns that a folder takes its contents', () => {
    renderDelete([folder('docs'), file('report.pdf')])
    expect(
      screen.getByRole('dialog', { name: 'Delete 2 items?' }),
    ).toBeDefined()
    expect(
      screen.getByText(/also delete everything in the folder\./),
    ).toBeDefined()
  })

  it('names the first five of many entries and counts the rest', () => {
    renderDelete([1, 2, 3, 4, 5, 6, 7].map((n) => file(`photo-${n}.jpg`)))
    expect(screen.getAllByRole('listitem').map((li) => li.textContent)).toEqual(
      [1, 2, 3, 4, 5].map((n) => `photo-${n}.jpg`).concat('and 2 more'),
    )
  })

  it('keeps the extension of a name too long to spell out', () => {
    renderDelete([file(`${'quarterly-'.repeat(12)}final-v2.pdf`)])
    expect(screen.getByRole('dialog').textContent).toMatch(
      /Delete quarterly-.*….*final-v2\.pdf\?/,
    )
  })
})
