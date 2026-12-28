// @vitest-environment happy-dom
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import { FlowgraphTypeID } from '@s4wave/sdk/flowgraph/flowgraph_typeid.pb.js'

import { FlowgraphPanel } from './FlowgraphPanel.js'
import type { ResolvedFlowgraphOverlay } from './flowgraph-layer.js'

afterEach(() => {
  cleanup()
})

describe('FlowgraphPanel', () => {
  it('lists unplaced nodes and opens each selected node host', () => {
    const overlay: ResolvedFlowgraphOverlay = {
      flowgraphKey: 'flowgraph/lab',
      flowgraphName: 'Lab Pipeline',
      placed: [
        {
          id: 'detector',
          nodeId: 'detector',
          typeId: 'scene/tagdetector',
          hostKey: 'device/bench',
          hostType: DeviceTypeID,
          hostFrameKey: 'frame/bench',
          position: [1, 0, -2],
        },
      ],
      unplaced: [
        {
          id: 'offsite',
          nodeId: 'offsite',
          typeId: 'alarm/watch',
          hostKey: 'device/cloud',
          hostType: DeviceTypeID,
          reason: 'Host has no position in this Scene',
        },
        {
          id: 'unassigned',
          nodeId: 'unassigned',
          typeId: 'step',
          hostKey: null,
          hostType: '',
          reason: 'No host assigned',
        },
      ],
      cables: [],
    }
    const onOpen = vi.fn()
    render(<FlowgraphPanel overlay={overlay} onOpen={onOpen} />)

    const unplacedList = screen.getByTestId('flowgraph-unplaced-nodes')
    expect(unplacedList.textContent).toContain('offsite')
    expect(unplacedList.textContent).toContain('device/cloud')
    expect(unplacedList.textContent).toContain('unassigned')
    expect(unplacedList.textContent).toContain('No host assigned')

    const placedList = screen.getByTestId('flowgraph-placed-nodes')
    expect(placedList.textContent).toContain('detector')
    expect(placedList.textContent).toContain('device/bench')

    // Selecting a placed node opens its host.
    fireEvent.click(
      placedList.querySelector('[data-flowgraph-node="detector"]')!,
    )
    expect(onOpen).toHaveBeenLastCalledWith({
      objectKey: 'device/bench',
      objectType: DeviceTypeID,
    })

    // Selecting an unplaced node with a host opens its host.
    fireEvent.click(
      unplacedList.querySelector('[data-flowgraph-node="offsite"]')!,
    )
    expect(onOpen).toHaveBeenLastCalledWith({
      objectKey: 'device/cloud',
      objectType: DeviceTypeID,
    })

    // Selecting an unplaced node with no host opens the Flowgraph.
    fireEvent.click(
      unplacedList.querySelector('[data-flowgraph-node="unassigned"]')!,
    )
    expect(onOpen).toHaveBeenLastCalledWith({
      objectKey: 'flowgraph/lab',
      objectType: FlowgraphTypeID,
    })
  })
})
