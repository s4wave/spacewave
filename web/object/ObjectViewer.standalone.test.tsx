import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'

import { useBottomBarSetOpenMenu } from '@s4wave/web/frame/bottom-bar-context.js'

import { ObjectViewer } from './ObjectViewer.js'

vi.mock('./ObjectViewerContent.js', () => ({
  ObjectViewerContent: () => <div>viewer content</div>,
}))

// The viewer hook stands in with a bar button and a Details overlay whose Close
// uses the bar the hook runs in, as the real hook does.
vi.mock('./useObjectViewer.js', () => ({
  useObjectViewer: () => {
    const setOpenMenu = useBottomBarSetOpenMenu()
    return {
      objectState: { value: {}, loading: false, error: null, retry: vi.fn() },
      typeID: 'demo',
      objectKey: 'demo',
      visibleComponents: [],
      viewerContextValue: { visibleComponents: [], onSelectComponent: vi.fn() },
      buttonRender: (_selected: boolean, onClick: () => void) => (
        <button type="button" onClick={onClick}>
          Demo
        </button>
      ),
      overlayContent: (
        <button type="button" onClick={() => setOpenMenu?.('')}>
          Close
        </button>
      ),
    }
  },
}))

describe('standalone ObjectViewer', () => {
  afterEach(cleanup)

  it('closes its Details from inside them', () => {
    render(
      <ObjectViewer
        objectInfo={
          {
            info: { case: 'worldObjectInfo', value: { objectKey: 'demo' } },
          } as never
        }
        worldState={{ value: {}, loading: false, error: null } as never}
        standalone
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Demo' }))
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('button', { name: 'Close' })).toBeNull()
  })
})
