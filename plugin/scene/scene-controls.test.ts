import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { PerspectiveCamera, Scene, Vector3, type Sprite } from 'three'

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
function view() {
  const dom = document.createElement('div')
  Object.defineProperty(dom, 'clientWidth', { value: WIDTH })
  Object.defineProperty(dom, 'clientHeight', { value: HEIGHT })
  dom.getBoundingClientRect = () => new DOMRect(0, 0, WIDTH, HEIGHT)
  document.body.appendChild(dom)
  const camera = new PerspectiveCamera(50, WIDTH / HEIGHT, 0.05, 1e9)
  const scene = new Scene()
  const globe = globeGroup()
  placeGlobe(globe, {
    latitude: 37.7749,
    longitude: -122.4194,
    height: 10,
    heading: 30,
  })
  scene.add(globe)
  scene.updateMatrixWorld()
  const controls = globeControls(camera, dom, scene, globe)
  controls.look(new Vector3(0, 3, 5), new Vector3())
  const pin = scene.getObjectByName('room-pin') as Sprite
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
  return { camera, controls, pin, zoom, pinAt, centerAt }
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
})
