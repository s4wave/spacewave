import { GlobeControls, WGS84_ELLIPSOID } from '3d-tiles-renderer/three'
import {
  Group,
  Mesh,
  MeshBasicMaterial,
  PerspectiveCamera,
  SphereGeometry,
  Vector3,
  type Camera,
  type Object3D,
} from 'three'
import { OrbitControls } from 'three/addons/controls/OrbitControls.js'

import type { GeodeticAnchor } from '@s4wave/sdk/scene/scene.pb.js'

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
  // subscribe calls onChange as the camera moves and onEnd when a gesture
  // ends, and returns the unsubscribe.
  subscribe(onChange: () => void, onEnd: () => void): () => void
  dispose(): void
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

// RoomGlobeControls is GlobeControls at a room's scale. The base class
// holds the near plane at 1 m or more by the surface, sized for terrain,
// which would cut through a room; this one lowers it to a thousandth of the
// camera's height above the ellipsoid, down to ROOM_NEAR.
class RoomGlobeControls extends GlobeControls {
  private readonly local = new Vector3()

  override adjustCamera(camera: Camera) {
    super.adjustCamera(camera)
    if (!(camera instanceof PerspectiveCamera) || !this.ellipsoid) return
    this.local.copy(camera.position).applyMatrix4(this.ellipsoidFrameInverse)
    const height = this.ellipsoid.getPositionElevation(this.local)
    camera.near = Math.min(camera.near, Math.max(ROOM_NEAR, height / 1000))
    camera.updateProjectionMatrix()
  }
}

// globeControls drives camera over the Earth around an anchored root frame,
// raycasting scene for the surface the pointer grabs, with the pointer on
// dom. globe is the group that holds the Earth in the root frame's
// coordinates; placeGlobe moves it to an anchor.
export function globeControls(
  camera: Camera,
  dom: HTMLElement,
  scene: Object3D,
  globe: Group,
): SceneControls {
  const controls = new RoomGlobeControls(scene, camera, dom)
  controls.setEllipsoid(WGS84_ELLIPSOID, globe)
  controls.minDistance = ROOM_REACH
  controls.cameraRadius = ROOM_REACH
  return {
    get enabled() {
      return controls.enabled
    },
    set enabled(on: boolean) {
      controls.enabled = on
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
    update: () => controls.update(),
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
    dispose: () => controls.dispose(),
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
