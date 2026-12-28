// @vitest-environment happy-dom
import { afterEach, describe, expect, it } from 'vitest'
import {
  Matrix4,
  PerspectiveCamera,
  Vector2,
  Vector3,
  type LineSegments,
  type Mesh,
} from 'three'

import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import { Flowgraph } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import { Scene } from '@s4wave/sdk/scene/scene.pb.js'

import {
  hostPositionsFromMarkers,
  resolveFlowgraphOverlay,
  sceneFlowgraphLayer,
  unquoteNodeId,
  type FlowgraphOverlayData,
} from './flowgraph-layer.js'
import { FlowgraphOverlayLayer } from './flowgraph-view.js'
import type { FrameMarker } from './marker-layer.js'

afterEach(() => {
  document.body.innerHTML = ''
})

function makeOverlayData(): FlowgraphOverlayData {
  const flowgraph = Flowgraph.create({
    name: 'Lab Pipeline',
    nodes: {
      detector: { typeId: 'scene/tagdetector' },
      recorder: { typeId: 'scene/poserecorder' },
      offsite: { typeId: 'alarm/watch' },
      unassigned: { typeId: 'step' },
    },
    connections: {
      c1: {
        outputNode: 'detector',
        outputPort: 'poses',
        inputNode: 'recorder',
        inputPort: 'poses',
      },
      c2: {
        outputNode: 'detector',
        outputPort: 'alerts',
        inputNode: 'offsite',
        inputPort: 'in',
      },
    },
  })
  return {
    flowgraphKey: 'flowgraph/lab',
    flowgraph,
    placements: new Map([
      ['detector', [{ kind: 'device', objectKey: 'device/bench' }]],
      ['recorder', [{ kind: 'device', objectKey: 'device/rack' }]],
      ['offsite', [{ kind: 'device', objectKey: 'device/cloud' }]],
    ]),
    hostTypes: new Map([
      ['device/bench', DeviceTypeID],
      ['device/rack', DeviceTypeID],
      ['device/cloud', DeviceTypeID],
    ]),
  }
}

function makeMarkers(): FrameMarker[] {
  return [
    {
      id: 'frame/bench device/bench',
      frameKey: 'frame/bench',
      objectKey: 'device/bench',
      objectType: DeviceTypeID,
      matrix: new Matrix4().makeTranslation(1.5, 0.5, -2),
      shape: { kind: 'dot' },
    },
    {
      id: 'frame/rack device/rack',
      frameKey: 'frame/rack',
      objectKey: 'device/rack',
      objectType: DeviceTypeID,
      matrix: new Matrix4().makeTranslation(-3, 1.25, 4),
      shape: { kind: 'dot' },
    },
  ]
}

describe('flowgraph-layer', () => {
  it('extracts a FlowgraphLayer from Scene and unquotes placement labels', () => {
    const scene = Scene.create({
      name: 'Lab',
      rootFrame: 'scene/lab/root',
      layers: [
        {
          id: 'flowgraph',
          body: {
            case: 'flowgraph',
            value: { flowgraphKey: 'flowgraph/lab' },
          },
        },
      ],
    })
    expect(sceneFlowgraphLayer(scene)).toEqual({
      id: 'flowgraph',
      flowgraphKey: 'flowgraph/lab',
    })
    expect(unquoteNodeId('"detector-1"')).toBe('detector-1')
    expect(unquoteNodeId('plain')).toBe('plain')
  })

  it('places nodes at their host positions and lists nodes with no known position', () => {
    const overlay = resolveFlowgraphOverlay(
      makeOverlayData(),
      hostPositionsFromMarkers(makeMarkers()),
    )

    expect(overlay.placed).toEqual([
      {
        id: 'detector',
        nodeId: 'detector',
        typeId: 'scene/tagdetector',
        hostKey: 'device/bench',
        hostType: DeviceTypeID,
        hostFrameKey: 'frame/bench',
        position: [1.5, 0.5, -2],
      },
      {
        id: 'recorder',
        nodeId: 'recorder',
        typeId: 'scene/poserecorder',
        hostKey: 'device/rack',
        hostType: DeviceTypeID,
        hostFrameKey: 'frame/rack',
        position: [-3, 1.25, 4],
      },
    ])

    // Nodes with an unplaced host or no host are listed, never placed.
    expect(overlay.unplaced).toEqual([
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
    ])

    // Only the cable between two placed nodes is emitted.
    expect(overlay.cables).toEqual([
      {
        id: 'c1:detector->recorder',
        connectionId: 'c1',
        fromNodeId: 'detector',
        toNodeId: 'recorder',
        fromFrameKey: 'frame/bench',
        toFrameKey: 'frame/rack',
        from: [1.5, 0.5, -2],
        to: [-3, 1.25, 4],
      },
    ])
  })

  it('renders placed nodes at host positions, picks the host, and follows live host movement', () => {
    const overlay = resolveFlowgraphOverlay(
      makeOverlayData(),
      hostPositionsFromMarkers(makeMarkers()),
    )
    const layer = new FlowgraphOverlayLayer()
    layer.sync(overlay)

    // Placed nodes sit at their host coordinates; unplaced nodes are absent from 3D.
    const detector = layer.group.getObjectByName(
      'flowgraph-node:detector',
    ) as Mesh
    const recorder = layer.group.getObjectByName(
      'flowgraph-node:recorder',
    ) as Mesh
    expect(detector.position.toArray()).toEqual([1.5, 0.5, -2])
    expect(recorder.position.toArray()).toEqual([-3, 1.25, 4])
    expect(
      layer.group.getObjectByName('flowgraph-node:offsite'),
    ).toBeUndefined()
    expect(
      layer.group.getObjectByName('flowgraph-node:unassigned'),
    ).toBeUndefined()

    // Picking the placed node returns its host to open.
    const width = 800
    const height = 600
    const dom = document.createElement('div')
    dom.getBoundingClientRect = () => new DOMRect(0, 0, width, height)
    document.body.appendChild(dom)
    const camera = new PerspectiveCamera(50, width / height, 0.05, 1000)
    camera.position.set(1.5, 0.5, 3)
    camera.lookAt(1.5, 0.5, -2)
    camera.updateMatrixWorld()
    const projected = new Vector3(1.5, 0.5, -2).project(camera)
    const pixel = new Vector2(
      ((projected.x + 1) / 2) * width,
      ((1 - projected.y) / 2) * height,
    )
    const picked = layer.pick(camera, dom, pixel)
    expect(picked).toMatchObject({
      objectKey: 'device/bench',
      objectType: DeviceTypeID,
      nodeId: 'detector',
    })

    // Live movement updates both node and cable endpoints; a gap hides them.
    layer.move(
      new Map([['frame/bench', new Matrix4().makeTranslation(5, 2, 0)]]),
    )
    expect(detector.position.toArray()).toEqual([5, 2, 0])
    const cables = layer.group.getObjectByName(
      'flowgraph-cables',
    ) as LineSegments
    expect([...cables.geometry.getAttribute('position').array]).toEqual([
      5, 2, 0, -3, 1.25, 4,
    ])

    layer.move(new Map([['frame/bench', null]]))
    expect(detector.visible).toBe(false)
    expect(cables.geometry.drawRange.count).toBe(0)
    layer.dispose()
  })
})
