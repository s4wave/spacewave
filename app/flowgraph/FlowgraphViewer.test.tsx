import React from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'

import {
  FlowgraphBindingState,
  FlowgraphPlacementKind,
  FlowgraphPortDirection,
  type FlowgraphSnapshot,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

const h = vi.hoisted(() => ({
  update: vi.fn().mockResolvedValue({}),
  navigateToObjects: vi.fn(),
  streamRetry: vi.fn(),
}))

const sampleSnapshot: FlowgraphSnapshot = {
  revision: 4n,
  state: {
    name: 'GLaDOS Space',
    trial: {
      trialId: 'trial-4',
      acceptedRevision: 3n,
      deadlineUnixSeconds: 1900000000n,
      confirmed: false,
    },
    nodes: {
      ops: {
        typeId: 'event-source',
        objectKey: 'glados/matrix-rooms/ops',
        reads: false,
        parameters: {},
        ports: [
          {
            name: 'message',
            direction: FlowgraphPortDirection.OUTPUT,
            typeId: 'activation',
            condition: '',
          },
        ],
      },
      design: {
        typeId: 'step',
        objectKey: '',
        reads: false,
        parameters: {},
        ports: [
          {
            name: 'in',
            direction: FlowgraphPortDirection.INPUT,
            typeId: 'activation',
            condition: '',
          },
          {
            name: 'done',
            direction: FlowgraphPortDirection.OUTPUT,
            typeId: 'activation',
            condition: '',
          },
        ],
        step: {
          prompt: '',
          skills: [],
          keyed: true,
          failurePort: '',
          compositeFlowgraphKey: 'flowgraph/design-composite',
        },
      },
    },
    connections: {
      'ops-to-design': {
        outputNode: 'ops',
        outputPort: 'message',
        inputNode: 'design',
        inputPort: 'in',
      },
    },
  },
  placements: {
    ops: {
      copies: [
        {
          kind: FlowgraphPlacementKind.DEVICE,
          objectKey: 'device/thumper',
        },
      ],
    },
  },
  bindings: {
    ops: {
      objectKey: 'glados/matrix-rooms/ops',
      typeId: '',
      state: FlowgraphBindingState.UNAVAILABLE,
      ports: [],
    },
  },
}

vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: () => ({
    value: {
      watch: vi.fn(),
      update: h.update,
    },
    loading: false,
    error: null,
    retry: vi.fn(),
  }),
}))

vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: () => ({
    value: sampleSnapshot,
    loading: false,
    error: null,
    retry: h.streamRetry,
  }),
}))

vi.mock('@s4wave/web/contexts/SpaceContainerContext.js', () => ({
  SpaceContainerContext: {
    useContext: () => ({
      navigateToObjects: h.navigateToObjects,
    }),
  },
}))

import { FlowgraphViewer } from './FlowgraphViewer.js'

const sampleObjectInfo = {
  info: {
    case: 'worldObjectInfo' as const,
    value: {
      objectKey: 'flowgraph/glados',
      objectType: 'flowgraph',
    },
  },
}

describe('FlowgraphViewer', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('renders nodes, UNAVAILABLE bindings, composite drill-down, cables, and trial confirmation', () => {
    render(
      <FlowgraphViewer
        objectInfo={sampleObjectInfo}
        worldState={{} as never}
      />,
    )

    expect(screen.getByText('GLaDOS Space')).toBeTruthy()
    expect(screen.getByText('UNAVAILABLE')).toBeTruthy()
    expect(
      screen.getByText('Trial trial-4 pending (rollback to rev 3)'),
    ).toBeTruthy()

    // Clicking the composite subgraph link drills down to the child Flowgraph.
    fireEvent.click(screen.getByText('flowgraph/design-composite'))
    expect(h.navigateToObjects).toHaveBeenCalledWith([
      'flowgraph/design-composite',
    ])

    // Confirming the trial writes setTrial with confirmed: true.
    fireEvent.click(screen.getByText('Confirm trial'))
    expect(h.update).toHaveBeenCalledWith({
      setTrial: expect.objectContaining({
        trialId: 'trial-4',
        confirmed: true,
      }),
    })
  })

  it('wires a new cable between ports and disconnects an existing cable', async () => {
    render(
      <FlowgraphViewer
        objectInfo={sampleObjectInfo}
        worldState={{} as never}
      />,
    )

    // Select ops.message output, then connect to design.in input.
    fireEvent.click(screen.getByText('out:message'))
    await act(async () => {
      fireEvent.click(screen.getByText('in:in'))
    })
    expect(h.update).toHaveBeenCalledWith({
      setConnections: {
        'ops.message->design.in': {
          outputNode: 'ops',
          outputPort: 'message',
          inputNode: 'design',
          inputPort: 'in',
        },
      },
    })

    // Disconnect the existing cable.
    await act(async () => {
      fireEvent.click(screen.getByLabelText('Disconnect ops-to-design'))
    })
    expect(h.update).toHaveBeenCalledWith({
      removeConnectionIds: ['ops-to-design'],
    })
  })
})
