import React from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { keysWorld } from '@s4wave/web/test/world-query.js'

const h = vi.hoisted(() => ({
  t: undefined as unknown as WizardTestWorld,
  navigateToObjects: vi.fn(),
  persistDraftState: vi.fn().mockResolvedValue(undefined),
  handleUpdateName: vi.fn(),
  handleBack: vi.fn(),
  handleCancel: vi.fn().mockResolvedValue(undefined),
  toastSuccess: vi.fn(),
  toastError: vi.fn(),
  state: {
    step: 0,
    targetTypeId: 'notes/notebook',
    targetKeyPrefix: 'notebook/',
    name: 'Notebook',
  },
  localName: 'Notebook',
  worldKeys: [] as string[],
}))

vi.mock('@s4wave/app/wizard/useWizardState.js', () => ({
  useWizardState: () => ({
    objectKey: 'wizard/notes/test',
    state: h.state,
    localName: h.localName,
    sessionPeerId: 'peer-1',
    spaceSettings: { indexPath: 'wizard/notes/test' },
    spaceWorld: h.t.world,
    navigateToObjects: h.navigateToObjects,
    persistDraftState: h.persistDraftState,
    handleUpdateName: h.handleUpdateName,
    handleBack: h.handleBack,
    cancel: { status: 'idle' },
    handleCancel: h.handleCancel,
  }),
}))

vi.mock('@s4wave/app/wizard/WizardShell.js', () => ({
  WizardShell: ({
    title,
    action,
    finish,
  }: {
    title: React.ReactNode
    action: WizardAction
    finish: WizardFinishState
  }) => (
    <>
      <button
        type="button"
        aria-label="create"
        disabled={action.kind !== 'finish' || !action.ready}
        onClick={action.kind === 'finish' ? action.onFinish : undefined}
      >
        {title}
      </button>
      {finish.status === 'failed' && <div role="alert">{finish.error}</div>}
    </>
  ),
}))

vi.mock('@s4wave/web/ui/toaster.js', () => ({
  toast: {
    success: h.toastSuccess,
    error: h.toastError,
  },
}))

vi.mock('@s4wave/web/ui/loading/LoadingCard.js', () => ({
  LoadingCard: ({ view }: { view: { title?: string } }) => (
    <div>{view.title}</div>
  ),
}))

import type { WizardFinishState } from '@s4wave/app/wizard/wizard-finish.js'
import type { WizardAction } from '@s4wave/app/wizard/WizardShell.js'
import {
  wizardTestWorld,
  type WizardTestWorld,
} from '@s4wave/app/wizard/wizard-test-world.js'
import { NotesWizardViewer } from './NotesWizardViewer.js'
import { CreateBlogOp } from './proto/blog.pb.js'
import { CreateBlogOpTypeID } from './proto/blog_typeid.pb.js'
import { CreateDocumentationOp } from './proto/docs.pb.js'
import { CreateDocumentationOpTypeID } from './proto/docs_typeid.pb.js'
import { InitNotebookOp } from './proto/notebook.pb.js'
import { InitNotebookOpTypeID } from './proto/notebook_typeid.pb.js'

describe('NotesWizardViewer', () => {
  beforeEach(() => {
    h.state = {
      step: 0,
      targetTypeId: 'notes/notebook',
      targetKeyPrefix: 'notebook/',
      name: 'Notebook',
    }
    h.localName = 'Notebook'
    h.worldKeys = []
    h.t = wizardTestWorld(['wizard/notes/test'], 'wizard/notes/test', {
      ...keysWorld(() => h.worldKeys),
    })
  })

  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  // opData returns the data of the op the Finish applied, by op id.
  function opData(opId: string) {
    const data = h.t.opData.get(opId)
    if (!data) throw new Error('expected op ' + opId)
    return data
  }

  function renderViewer() {
    return render(
      <NotesWizardViewer
        objectInfo={{}}
        worldState={{
          value: {} as never,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )
  }

  it('finalizes a notebook through the plugin-owned create op', async () => {
    const user = userEvent.setup()
    renderViewer()

    await user.click(screen.getByRole('button', { name: 'create' }))

    await waitFor(() => {
      expect(h.navigateToObjects).toHaveBeenCalledWith(['notebook-1'])
    })
    expect(InitNotebookOp.fromBinary(opData(InitNotebookOpTypeID))).toEqual({
      notebookObjectKey: 'notebook-1',
      unixfsObjectKey: 'notebook-1-fs',
      name: 'Notebook',
      timestamp: expect.any(Date),
    })
    // The create, the index move and the wizard delete commit together. The
    // test World does not make the plugin's notebook, so the test World
    // records no ending for the notebook.
    expect(h.t.state).toEqual({
      objects: new Set(),
      indexPath: 'notebook-1',
      creates: [InitNotebookOpTypeID],
      endings: new Map(),
    })
    expect(h.navigateToObjects).toHaveBeenCalledWith(['notebook-1'])
    expect(h.toastSuccess).toHaveBeenCalledWith('Created Notebook')
  })

  it('finalizes documentation through the plugin-owned create op', async () => {
    const user = userEvent.setup()
    h.state = {
      step: 0,
      targetTypeId: 'notes/docs',
      targetKeyPrefix: 'docs/',
      name: 'Documentation',
    }
    h.localName = 'Documentation'
    h.worldKeys = ['documentation-1']
    renderViewer()

    await user.click(screen.getByRole('button', { name: 'create' }))

    await waitFor(() => {
      expect(h.navigateToObjects).toHaveBeenCalledWith(['documentation-2'])
    })
    expect(
      CreateDocumentationOp.fromBinary(opData(CreateDocumentationOpTypeID)),
    ).toEqual({
      objectKey: 'documentation-2',
      name: 'Documentation',
      timestamp: expect.any(Date),
    })
    expect(h.t.state.indexPath).toBe('documentation-2')
  })

  it('finalizes a blog through the plugin-owned create op', async () => {
    const user = userEvent.setup()
    h.state = {
      step: 0,
      targetTypeId: 'notes/blog',
      targetKeyPrefix: 'blog/',
      name: 'Blog',
    }
    h.localName = 'Blog'
    renderViewer()

    await user.click(screen.getByRole('button', { name: 'create' }))

    await waitFor(() => {
      expect(h.navigateToObjects).toHaveBeenCalledWith(['blog-1'])
    })
    expect(CreateBlogOp.fromBinary(opData(CreateBlogOpTypeID))).toEqual({
      objectKey: 'blog-1',
      name: 'Blog',
      timestamp: expect.any(Date),
    })
    expect(h.t.state.indexPath).toBe('blog-1')
  })

  it('keeps the wizard and writes nothing when the wizard delete fails, then Retry finishes once', async () => {
    const user = userEvent.setup()
    h.t.failOn = 'delete'
    renderViewer()

    // The create applied, but the failed delete discards it with the rest.
    await user.click(screen.getByRole('button', { name: 'create' }))
    expect((await screen.findByRole('alert')).textContent).toBe('delete failed')
    expect(h.t.state).toEqual({
      objects: new Set(['wizard/notes/test']),
      indexPath: 'wizard/notes/test',
      creates: [],
      endings: new Map(),
    })
    expect(h.navigateToObjects).not.toHaveBeenCalled()

    // Retry runs the whole Finish again and creates one notebook.
    h.t.failOn = undefined
    await user.click(screen.getByRole('button', { name: 'create' }))
    await waitFor(() => {
      expect(h.navigateToObjects).toHaveBeenCalledWith(['notebook-1'])
    })
    expect(h.t.state.creates).toEqual([InitNotebookOpTypeID])
  })

  it('does not finalize unknown notes wizard targets', async () => {
    const user = userEvent.setup()
    h.state = {
      step: 0,
      targetTypeId: 'notes/unknown',
      targetKeyPrefix: 'notes/',
      name: 'Unknown',
    }
    h.localName = 'Unknown'
    renderViewer()

    const button = screen.getByRole<HTMLButtonElement>('button', {
      name: 'create',
    })
    expect(button.disabled).toBe(true)
    await user.click(button)

    expect(h.t.calls).toEqual([])
  })
})
