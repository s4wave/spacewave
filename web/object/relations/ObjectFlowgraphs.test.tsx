import { useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'

import { Flowgraph } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import {
  readObjectUses,
  type ObjectUse,
} from '@s4wave/sdk/flowgraph/object-uses.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { HistoryRouter } from '@s4wave/web/router/HistoryRouter.js'
import { useHistory } from '@s4wave/web/router/history-router-context.js'
import { useNavigate, usePath } from '@s4wave/web/router/router-context.js'

import { ObjectFlowgraphsList } from './ObjectFlowgraphs.js'

afterEach(() => cleanup())

describe('ObjectFlowgraphsList', () => {
  it('renders nothing for zero matches and opens directly for one single-replica match', () => {
    const onOpen = vi.fn()
    const { container, rerender } = render(
      <ObjectFlowgraphsList uses={[]} onOpenObject={onOpen} />,
    )
    expect(container.textContent).toBe('')

    const one: ObjectUse[] = [
      {
        flowgraphKey: 'flowgraph/cam',
        flowgraphName: 'Camera pipeline',
        nodeId: 'front-cam',
        placed: false,
        deviceKeys: ['devices/a'],
      },
    ]
    rerender(<ObjectFlowgraphsList uses={one} onOpenObject={onOpen} />)
    fireEvent.click(screen.getByRole('button', { name: /Camera pipeline/i }))
    expect(onOpen).toHaveBeenCalledWith('flowgraph/cam/-/node/front-cam')
  })

  it('expands one branch at a time across hosted services including two replicas', () => {
    const onOpen = vi.fn()
    const uses: ObjectUse[] = [
      {
        flowgraphKey: 'flowgraph/alpha',
        flowgraphName: 'Alpha graph',
        nodeId: 'cam',
        placed: true,
        deviceKeys: ['devices/a'],
      },
      {
        flowgraphKey: 'flowgraph/beta',
        flowgraphName: 'Beta replicas',
        nodeId: 'relay',
        placed: true,
        deviceKeys: ['devices/a', 'devices/b'],
      },
    ]
    render(<ObjectFlowgraphsList uses={uses} onOpenObject={onOpen} />)

    const alphaBtn = screen.getByRole('button', { name: /Alpha graph/i })
    const betaBtn = screen.getByRole('button', { name: /Beta replicas/i })
    expect(alphaBtn.getAttribute('aria-expanded')).toBe('false')
    expect(betaBtn.getAttribute('aria-expanded')).toBe('false')

    // Expand branch 1; branch 2 stays collapsed.
    fireEvent.click(alphaBtn)
    expect(alphaBtn.getAttribute('aria-expanded')).toBe('true')
    expect(screen.getByText('Runs cam')).toBeTruthy()
    expect(screen.queryByText('2 replicas')).toBeNull()

    // Expanding branch 2 collapses branch 1 and shows both replica Devices.
    fireEvent.click(betaBtn)
    expect(alphaBtn.getAttribute('aria-expanded')).toBe('false')
    expect(betaBtn.getAttribute('aria-expanded')).toBe('true')
    expect(screen.queryByText('Runs cam')).toBeNull()
    expect(screen.getByText('2 replicas')).toBeTruthy()
    expect(screen.getByText('devices/a')).toBeTruthy()
    expect(screen.getByText('devices/b')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: 'devices/b' }))
    expect(onOpen).toHaveBeenCalledWith('devices/b')
  })
})

describe('readObjectUses restricted match hiding', () => {
  it('hides restricted Flowgraphs and their counts without error', async () => {
    const publicGraph = Flowgraph.toBinary({
      name: 'Public',
      nodes: { cam: { typeId: 'camera', objectKey: 'camera/front' } },
    })
    const fakeWorld = {
      listObjectsWithType: vi.fn(async () => [
        'flowgraph/public',
        'flowgraph/restricted',
      ]),
      getObjectBodies: vi.fn(async () => [
        { objectKey: 'flowgraph/public', exists: true, body: publicGraph },
        // Restricted graph returns exists: false under scoped authority.
        { objectKey: 'flowgraph/restricted', exists: false },
      ]),
      lookupGraphQuads: vi.fn(async () => ({ quads: [] })),
    } as unknown as IWorldState

    const uses = await readObjectUses(fakeWorld, 'camera/front')
    expect(uses).toHaveLength(1)
    expect(uses[0]?.flowgraphKey).toBe('flowgraph/public')
  })
})

describe('per-viewer local Back history', () => {
  function ViewerPane({ id }: { id: string }) {
    const [path, setPath] = useState('/camera/front')
    return (
      <HistoryRouter path={path} onNavigate={(to) => setPath(to.path)}>
        <ViewerControls id={id} />
      </HistoryRouter>
    )
  }

  function ViewerControls({ id }: { id: string }) {
    const path = usePath()
    const navigate = useNavigate()
    const history = useHistory()
    return (
      <div data-testid={`pane-${id}`}>
        <span data-testid={`path-${id}`}>{path}</span>
        <button
          type="button"
          onClick={() => navigate({ path: '/flowgraph/cam/-/node/front-cam' })}
        >
          open-{id}
        </button>
        <button type="button" onClick={() => history?.goBack()}>
          back-{id}
        </button>
      </div>
    )
  }

  it('keeps Back navigation strictly local to each viewer instance', () => {
    render(
      <>
        <ViewerPane id="alice" />
        <ViewerPane id="bob" />
      </>,
    )

    fireEvent.click(screen.getByRole('button', { name: 'open-alice' }))
    fireEvent.click(screen.getByRole('button', { name: 'open-bob' }))
    expect(screen.getByTestId('path-alice').textContent).toBe(
      '/flowgraph/cam/-/node/front-cam',
    )
    expect(screen.getByTestId('path-bob').textContent).toBe(
      '/flowgraph/cam/-/node/front-cam',
    )

    // Alice presses Back; Bob's viewer stays on the Flowgraph untouched.
    fireEvent.click(screen.getByRole('button', { name: 'back-alice' }))
    expect(screen.getByTestId('path-alice').textContent).toBe('/camera/front')
    expect(screen.getByTestId('path-bob').textContent).toBe(
      '/flowgraph/cam/-/node/front-cam',
    )
  })
})
