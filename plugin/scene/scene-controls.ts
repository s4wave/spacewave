import { GlobeControls, WGS84_ELLIPSOID } from '3d-tiles-renderer/three'
import {
  BufferAttribute,
  BufferGeometry,
  DataTexture,
  Group,
  LineBasicMaterial,
  LineLoop,
  MathUtils,
  Mesh,
  MeshBasicMaterial,
  PerspectiveCamera,
  SphereGeometry,
  Sprite,
  SpriteMaterial,
  Vector2,
  Vector3,
  type Camera,
  type Object3D,
} from 'three'
import { OrbitControls } from 'three/addons/controls/OrbitControls.js'

import {
  GeodeticAnchorSource,
  type GeodeticAnchor,
} from '@s4wave/sdk/scene/scene.pb.js'

import { anchorAccuracyMeters } from './anchor-info.js'
import { anchorMatrix } from './geodetic.js'

// SceneControls move the camera. A Scene with no place on the Earth orbits
// a target; an anchored Scene drives GlobeControls over the WGS84
// ellipsoid, so the person zooms from the room out to the globe and back
// with one set of controls and no mode to switch. The canvas's tools use
// only this interface.
export interface SceneControls {
  // enabled is false while a tool drags, so the camera holds still.
  enabled: boolean
  // look puts the camera at position, facing target.
  look(position: Vector3, target: Vector3): void
  // focus sets target to the point the camera turns about, where a new
  // placement starts, and returns it.
  focus(target: Vector3): Vector3
  // update applies the input since the last frame; the canvas calls it
  // once per drawn frame.
  update(): void
  // setAnchor updates the displayed anchor metadata (accuracy ring and source
  // styling) when the root frame's anchor changes.
  setAnchor?(anchor: GeodeticAnchor | null): void
  // setOnZoomedOut binds the callback notified when the camera crosses ROOM_FAR.
  setOnZoomedOut?(handler: ((zoomedOut: boolean) => void) | null): void
  // subscribe calls onChange as the camera moves and onEnd when a gesture
  // ends, and returns the unsubscribe.
  subscribe(onChange: () => void, onEnd: () => void): () => void
  dispose(): void
}

// GlobeControlsOptions configures zoomed-out anchor visuals and notifications.
export interface GlobeControlsOptions {
  anchor?: GeodeticAnchor | null
  onZoomedOut?: (zoomedOut: boolean) => void
}

// orbitControls orbits camera about a target, with the pointer on dom.
export function orbitControls(camera: Camera, dom: HTMLElement): SceneControls {
  const orbit = new OrbitControls(camera, dom)
  return {
    get enabled() {
      return orbit.enabled
    },
    set enabled(on: boolean) {
      orbit.enabled = on
    },
    look(position, target) {
      camera.position.copy(position)
      orbit.target.copy(target)
      orbit.update()
    },
    focus: (target) => target.copy(orbit.target),
    // OrbitControls moves the camera in its input handlers.
    update() {},
    subscribe(onChange, onEnd) {
      orbit.addEventListener('change', onChange)
      orbit.addEventListener('end', onEnd)
      return () => {
        orbit.removeEventListener('change', onChange)
        orbit.removeEventListener('end', onEnd)
      }
    },
    dispose: () => orbit.dispose(),
  }
}

// ROOM_NEAR is the near plane in a room, in meters, so a marker an arm's
// length away still draws.
const ROOM_NEAR = 0.05

// ROOM_REACH is how close the camera may come to what it looks at, and how
// high it keeps above the surface below it, in meters: a room's scale, not
// terrain's.
const ROOM_REACH = 0.1

// ROOM_PICK is how near the pointer must pass to the room, in pixels, for
// a zoom from afar to head for it: a fingertip, since the room is far
// smaller than a pixel when the whole Earth is in view.
const ROOM_PICK = 24

// ROOM_FAR is the camera's distance from the room, in meters, beyond which
// a zoom aimed at the room heads for it and the room's pin shows. Nearer,
// the room is in plain view and a zoom goes where the pointer is.
export const ROOM_FAR = 1000

// GlobeZoom is the zoom state of GlobeControls that RoomGlobeControls
// steers. 3d-tiles-renderer 0.5.4 keeps it untyped: EnvironmentControls
// derives zoomDirection from the pointer, re-derives zoomPoint every frame
// through _updateZoomPoint, and moves the camera along zoomDirection by a
// share of its distance to zoomPoint. pointerTracker holds the pointer's
// latest position on the element.
interface GlobeZoom {
  pointerTracker: { getLatestPoint(target: Vector2): Vector2 | null }
  zoomDelta: number
  zoomPoint: Vector3
  zoomDirection: Vector3
  zoomPointSet: boolean
  zoomDirectionSet: boolean
  _zoomPointWasSet: boolean
  _updateZoom(): void
  _updateZoomPoint(): boolean
}

const globeZoom = GlobeControls.prototype as unknown as GlobeZoom

// RoomGlobeControls is GlobeControls at a room's scale, around a room at
// the scene's origin.
//
// The base class holds the near plane at 1 m or more by the surface, sized
// for terrain, which would cut through a room; this one lowers it to a
// thousandth of the camera's height above the ellipsoid, down to ROOM_NEAR.
//
// The base class zooms toward the surface under the pointer along the
// pointer's first ray. From the whole Earth one pixel spans kilometres, so
// zooming back in where the room was lands kilometres away. A zoom in from
// beyond ROOM_FAR whose ray passes within ROOM_PICK pixels of the room
// heads for the room itself instead, and keeps heading there while the
// pointer stays put. The base class turns the camera as it nears the ground, which moves
// the room off the pointer, so the aim holds by the pointer's position
// rather than by where the room draws.
// So zooming out from the room and back in at its pin returns to it, even
// though the splat takes no raycast and the ellipsoid lies below the room.
class RoomGlobeControls extends GlobeControls {
  private readonly local = new Vector3()
  private readonly toRoom = new Vector3()
  private readonly pointer = new Vector2()
  // aimedAt is where the pointer was when a zoom took aim at the room, or
  // null while no zoom heads for the room.
  private aimedAt: Vector2 | null = null
  // zoomingIn is whether this frame's zoom moves in.
  private zoomingIn = false

  override adjustCamera(camera: Camera) {
    super.adjustCamera(camera)
    if (!(camera instanceof PerspectiveCamera) || !this.ellipsoid) return
    this.local.copy(camera.position).applyMatrix4(this.ellipsoidFrameInverse)
    const height = this.ellipsoid.getPositionElevation(this.local)
    camera.near = Math.min(camera.near, Math.max(ROOM_NEAR, height / 1000))
    camera.updateProjectionMatrix()
  }

  // _updateZoom notes whether this frame zooms in, since the base class
  // clears zoomDelta before it asks _updateZoomPoint where to go.
  _updateZoom() {
    const zoom = this as unknown as GlobeZoom
    this.zoomingIn = zoom.zoomDelta > 0
    globeZoom._updateZoom.call(this)
  }

  // _updateZoomPoint aims a zoom in at the room; see the class.
  _updateZoomPoint(): boolean {
    const zoom = this as unknown as GlobeZoom
    if (!this.zoomingIn || !zoom.zoomDirectionSet || !this.aimsAtRoom(zoom)) {
      return globeZoom._updateZoomPoint.call(this)
    }
    zoom.zoomPoint.set(0, 0, 0)
    zoom.zoomDirection.copy(this.toRoom)
    zoom.zoomPointSet = true
    zoom._zoomPointWasSet = true
    return true
  }

  // aimsAtRoom reports whether the zoom heads for the room: the pointer has
  // stayed where a zoom took aim at the room, or the zoom's ray passes
  // within ROOM_PICK pixels of the room seen from afar. It leaves the
  // direction to the room in toRoom.
  private aimsAtRoom(zoom: GlobeZoom): boolean {
    const camera = this.camera
    const pointer = zoom.pointerTracker.getLatestPoint(this.pointer)
    if (!(camera instanceof PerspectiveCamera) || !pointer) {
      this.aimedAt = null
      return false
    }
    this.toRoom.copy(camera.position).negate().normalize()
    if (this.aimedAt?.equals(pointer)) return true
    const pick = ROOM_PICK * pixelAngle(camera, this.domElement)
    const aimed =
      roomFar(camera) && zoom.zoomDirection.angleTo(this.toRoom) <= pick
    this.aimedAt = aimed ? (this.aimedAt ?? new Vector2()).copy(pointer) : null
    return aimed
  }
}

// roomFar reports whether camera sees the room from beyond ROOM_FAR, on the
// room's side of the Earth: the root frame is Y-up, and +Y is the
// ellipsoid's normal at the anchor, so the room is above the camera's
// horizon while the camera is above the room's.
export function roomFar(camera: Camera): boolean {
  return camera.position.y > 0 && camera.position.length() > ROOM_FAR
}

// pixelAngle is the angle one pixel of dom spans through camera, in
// radians, at the middle of the view.
function pixelAngle(camera: PerspectiveCamera, dom: HTMLElement): number {
  const height = dom.clientHeight || 1
  return (
    (2 * Math.tan(MathUtils.degToRad(camera.fov) / 2)) / camera.zoom / height
  )
}

// ROOM_PIN is the room pin's diameter, in pixels.
const ROOM_PIN = 12

// ROOM_PIN_COLOR is the room pin's color, amber against the blue ellipsoid.
const ROOM_PIN_COLOR = 0xffa630

// roomPin is the dot that marks the room while the camera is far from it,
// a sprite at the root frame's origin that keeps ROOM_PIN pixels across at
// any distance. It takes no raycast: a zoom aimed at it heads for the room
// through RoomGlobeControls.
function roomPin(): Sprite {
  const size = 32
  const disc = new Uint8Array(size * size * 4)
  const r = size / 2
  for (let y = 0; y < size; y++) {
    for (let x = 0; x < size; x++) {
      const d = Math.hypot(x + 0.5 - r, y + 0.5 - r)
      const i = (y * size + x) * 4
      disc.fill(255, i, i + 3)
      disc[i + 3] = Math.round(255 * MathUtils.clamp(r - d, 0, 1))
    }
  }
  const map = new DataTexture(disc, size, size)
  map.needsUpdate = true
  const pin = new Sprite(
    new SpriteMaterial({
      map,
      color: ROOM_PIN_COLOR,
      sizeAttenuation: false,
      depthTest: false,
      transparent: true,
    }),
  )
  pin.name = 'room-pin'
  pin.renderOrder = 1
  pin.visible = false
  pin.raycast = () => {}
  return pin
}

// showRoomPin shows pin while camera sees the room from afar, sized to
// ROOM_PIN pixels of dom.
function showRoomPin(pin: Sprite, camera: Camera, dom: HTMLElement) {
  pin.visible = camera instanceof PerspectiveCamera && roomFar(camera)
  if (!pin.visible) return
  const size = ROOM_PIN * pixelAngle(camera as PerspectiveCamera, dom)
  pin.scale.set(size, size, 1)
}

// disposeRoomPin frees the pin's texture and material.
function disposeRoomPin(pin: Sprite) {
  pin.material.map?.dispose()
  pin.material.dispose()
}

// RING_SEGMENTS is the vertex count of the horizontal anchor accuracy ring.
const RING_SEGMENTS = 64

// accuracyRing draws a unit horizontal circle in the root frame's XZ plane,
// scaled to an anchor's accuracy radius in meters when zoomed out.
function accuracyRing(): LineLoop {
  const positions = new Float32Array(RING_SEGMENTS * 3)
  for (let i = 0; i < RING_SEGMENTS; i++) {
    const angle = (i / RING_SEGMENTS) * Math.PI * 2
    positions[i * 3] = Math.cos(angle)
    positions[i * 3 + 1] = 0
    positions[i * 3 + 2] = Math.sin(angle)
  }
  const geometry = new BufferGeometry()
  geometry.setAttribute('position', new BufferAttribute(positions, 3))
  const material = new LineBasicMaterial({
    color: ROOM_PIN_COLOR,
    transparent: true,
    opacity: 0.75,
    depthTest: false,
  })
  const ring = new LineLoop(geometry, material)
  ring.name = 'anchor-accuracy-ring'
  ring.renderOrder = 1
  ring.visible = false
  ring.raycast = () => {}
  return ring
}

// showAccuracyRing displays the anchor's accuracy circle when zoomed out and
// the anchor records a finite positive accuracy; old anchors keep it hidden.
function showAccuracyRing(
  ring: LineLoop,
  camera: Camera,
  anchor: GeodeticAnchor | null,
) {
  const accuracy = anchorAccuracyMeters(anchor)
  const visible =
    camera instanceof PerspectiveCamera && roomFar(camera) && accuracy !== null
  ring.visible = visible
  if (!visible || accuracy === null) return
  ring.scale.set(accuracy, 1, accuracy)
  const material = ring.material as LineBasicMaterial
  const measured = anchor?.source === GeodeticAnchorSource.MEASURED
  material.color.setHex(measured ? ROOM_PIN_COLOR : 0x94a3b8)
  material.opacity = measured ? 0.85 : 0.65
}

// disposeAccuracyRing frees the accuracy ring's geometry and material.
function disposeAccuracyRing(ring: LineLoop) {
  ring.geometry.dispose()
  ;(ring.material as LineBasicMaterial).dispose()
}

// globeControls drives camera over the Earth around an anchored root frame,
// raycasting scene for the surface the pointer grabs, with the pointer on
// dom. globe is the group that holds the Earth in the root frame's
// coordinates; placeGlobe moves it to an anchor. From afar a pin marks the
// room, an accuracy ring scales to the anchor's recorded uncertainty, and a
// zoom aimed at the pin returns to the room.
export function globeControls(
  camera: Camera,
  dom: HTMLElement,
  scene: Object3D,
  globe: Group,
  options?: GlobeControlsOptions,
): SceneControls {
  const controls = new RoomGlobeControls(scene, camera, dom)
  controls.setEllipsoid(WGS84_ELLIPSOID, globe)
  controls.minDistance = ROOM_REACH
  controls.cameraRadius = ROOM_REACH
  const pin = roomPin()
  const ring = accuracyRing()
  let currentAnchor: GeodeticAnchor | null = options?.anchor ?? null
  let onZoomedOut = options?.onZoomedOut ?? null
  let lastZoomedOut: boolean | undefined
  scene.add(pin, ring)
  return {
    get enabled() {
      return controls.enabled
    },
    set enabled(on: boolean) {
      controls.enabled = on
    },
    setAnchor(anchor) {
      currentAnchor = anchor
      showAccuracyRing(ring, camera, currentAnchor)
    },
    setOnZoomedOut(handler) {
      onZoomedOut = handler
      lastZoomedOut = undefined
    },
    look(position, target) {
      camera.position.copy(position)
      camera.lookAt(target)
      camera.updateMatrixWorld()
    },
    focus(target) {
      camera.updateMatrixWorld()
      controls.getPivotPoint(target)
      return target
    },
    update() {
      controls.update()
      showRoomPin(pin, camera, dom)
      showAccuracyRing(ring, camera, currentAnchor)
      const far = camera instanceof PerspectiveCamera && roomFar(camera)
      if (far !== lastZoomedOut) {
        lastZoomedOut = far
        onZoomedOut?.(far)
      }
    },
    subscribe(onChange, onEnd) {
      controls.addEventListener('change', onChange)
      controls.addEventListener('start', onChange)
      controls.addEventListener('end', onEnd)
      return () => {
        controls.removeEventListener('change', onChange)
        controls.removeEventListener('start', onChange)
        controls.removeEventListener('end', onEnd)
      }
    },
    dispose() {
      controls.dispose()
      scene.remove(pin, ring)
      disposeRoomPin(pin)
      disposeAccuracyRing(ring)
    },
  }
}

// globeGroup is the Earth in an anchored root frame's coordinates: a group
// whose matrix maps Earth-centered coordinates into the root frame, holding
// a faint wireframe of the ellipsoid until provider tiles draw the ground.
// Its ellipsoid never takes a raycast, so GlobeControls grabs the exact
// surface rather than the mesh's facets.
//
// The root frame stays at the scene's origin. three.js multiplies each
// object's model-view matrix in 64-bit floats before the GPU narrows it to
// 32 bits, so an object near the camera keeps millimetre precision wherever
// the camera goes, and nothing needs re-centering as it moves.
export function globeGroup(): Group {
  const globe = new Group()
  globe.name = 'globe'
  globe.matrixAutoUpdate = false
  const earth = new Mesh(
    new SphereGeometry(1, 96, 48),
    new MeshBasicMaterial({
      color: 0x4aa3ff,
      wireframe: true,
      transparent: true,
      opacity: 0.25,
    }),
  )
  // SphereGeometry's poles lie on its Y axis, which the turn lays on ECEF's
  // Z, so Y takes the polar radius.
  const r = WGS84_ELLIPSOID.radius
  earth.rotation.x = Math.PI / 2
  earth.scale.set(r.x, r.z, r.y)
  earth.raycast = () => {}
  globe.add(earth)
  return globe
}

// placeGlobe moves globe so the Earth sits around a root frame at anchor.
export function placeGlobe(globe: Group, anchor: GeodeticAnchor) {
  globe.matrix.copy(anchorMatrix(anchor).invert())
  globe.matrixWorldNeedsUpdate = true
}

// disposeGlobe frees the globe's ellipsoid mesh.
export function disposeGlobe(globe: Group) {
  globe.traverse((object) => {
    if (!(object instanceof Mesh)) return
    object.geometry.dispose()
    ;(object.material as MeshBasicMaterial).dispose()
  })
}
