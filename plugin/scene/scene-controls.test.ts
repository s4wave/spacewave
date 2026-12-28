import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  PerspectiveCamera,
  Scene,
  Vector3,
  type LineLoop,
  type Sprite,
} from 'three'

import {
  GeodeticAnchorSource,
  type GeodeticAnchor,
} from '@s4wave/sdk/scene/scene.pb.js'

import { globeControls, globeGroup, placeGlobe } from './scene-controls.js'

// at places event at (x, y), which happy-dom's event constructors leave out.
function at<E extends Event>(event: E, x: number, y: number): E {
  return Object.defineProperties(event, {
    clientX: { value: x },
    clientY: { value: y },
    pointerType: { value: 'mouse' },
  })
}

const WIDTH = 1280
const HEIGHT = 720

// view is an anchored Scene's camera and controls on a WIDTH by HEIGHT
// element, looking at the room from a few meters.
function view(
  anchor: GeodeticAnchor = {
    latitude: 37.7749,
    longitude: -122.4194,
    height: 10,
    heading: 30,
  },
  onZoomedOut?: (zoomedOut: boolean) => void,
) {
  const dom = document.createElement('div')
  Object.defineProperty(dom, 'clientWidth', { value: WIDTH })
  Object.defineProperty(dom, 'clientHeight', { value: HEIGHT })
  dom.getBoundingClientRect = () => new DOMRect(0, 0, WIDTH, HEIGHT)
  document.body.appendChild(dom)
  const camera = new PerspectiveCamera(50, WIDTH / HEIGHT, 0.05, 1e9)
  const scene = new Scene()
  const globe = globeGroup()
  placeGlobe(globe, anchor)
  scene.add(globe)
  scene.updateMatrixWorld()
  const controls = globeControls(camera, dom, scene, globe, {
    anchor,
    onZoomedOut,
  })
  controls.look(new Vector3(0, 3, 5), new Vector3())
  const pin = scene.getObjectByName('room-pin') as Sprite
  const ring = scene.getObjectByName('anchor-accuracy-ring') as LineLoop
  // zoom moves the pointer to (x, y) and scrolls steps wheel notches of
  // deltaY there, one frame each.
  const zoom = (x: number, y: number, deltaY: number, steps: number) => {
    document.dispatchEvent(at(new PointerEvent('pointermove'), x, y))
    for (let i = 0; i < steps; i++) {
      dom.dispatchEvent(
        at(new WheelEvent('wheel', { deltaY, deltaMode: 0 }), x, y),
      )
      vi.advanceTimersByTime(16)
      controls.update()
    }
  }
  // pinAt is where the room pin draws, in pixels; centerAt is where the
  // Earth's center does.
  const pinAt = () => screenAt(new Vector3())
  const centerAt = () =>
    screenAt(new Vector3().setFromMatrixPosition(globe.matrixWorld))
  const screenAt = (point: Vector3): [number, number] => {
    // The renderer updates the camera's matrices before each frame.
    camera.updateMatrixWorld()
    const p = point.project(camera)
    return [((p.x + 1) / 2) * WIDTH, ((1 - p.y) / 2) * HEIGHT]
  }
  return { camera, controls, pin, ring, zoom, pinAt, centerAt }
}

describe('globeControls', () => {
  beforeEach(() => vi.useFakeTimers({ toFake: ['performance'] }))
  afterEach(() => {
    vi.useRealTimers()
    document.body.innerHTML = ''
  })

  it('zooms out to the Earth and back in at the pin to the room', () => {
    const { camera, controls, pin, zoom, pinAt } = view()
    zoom(WIDTH / 2, HEIGHT / 2, 1000, 60)
    expect(camera.position.length()).toBeGreaterThan(1e7)
    expect(pin.visible).toBe(true)

    const [x, y] = pinAt()
    zoom(x, y, -1000, 60)
    expect(camera.position.length()).toBeLessThan(1)
    expect(pin.visible).toBe(false)
    controls.dispose()
  })

  it('zooms in away from the pin to where the pointer is', () => {
    const { camera, controls, zoom, pinAt, centerAt } = view()
    zoom(WIDTH / 2, HEIGHT / 2, 1000, 60)
    const [x, y] = centerAt()
    const [px, py] = pinAt()
    expect(Math.hypot(x - px, y - py)).toBeGreaterThan(48)
    zoom(x, y, -1000, 60)
    expect(camera.position.length()).toBeGreaterThan(1e4)
    expect(camera.position.length()).toBeLessThan(1e7)
    controls.dispose()
  })

  it('shows anchor accuracy ring and reports zoomedOut when zoomed out, and hides ring for old anchors', () => {
    const events: boolean[] = []
    const { controls, pin, ring, zoom, pinAt } = view(
      {
        latitude: 37.7749,
        longitude: -122.4194,
        height: 10,
        heading: 30,
        accuracyMeters: 25,
        source: GeodeticAnchorSource.MEASURED,
      },
      (far) => events.push(far),
    )
    controls.update()
    expect(ring.visible).toBe(false)
    expect(events).toEqual([false])

    zoom(WIDTH / 2, HEIGHT / 2, 1000, 60)
    expect(pin.visible).toBe(true)
    expect(ring.visible).toBe(true)
    expect(ring.scale.x).toBe(25)
    expect(ring.scale.z).toBe(25)
    expect(events).toEqual([false, true])

    const [x, y] = pinAt()
    zoom(x, y, -1000, 60)
    expect(ring.visible).toBe(false)
    expect(events).toEqual([false, true, false])
    controls.dispose()

    // An old anchor without accuracy keeps the ring hidden while still reporting zoomedOut.
    const oldEvents: boolean[] = []
    const legacy = view(
      { latitude: 37.7749, longitude: -122.4194, height: 10, heading: 30 },
      (far) => oldEvents.push(far),
    )
    legacy.zoom(WIDTH / 2, HEIGHT / 2, 1000, 60)
    expect(legacy.pin.visible).toBe(true)
    expect(legacy.ring.visible).toBe(false)
    expect(oldEvents.at(-1)).toBe(true)
    legacy.controls.dispose()
  })
})
