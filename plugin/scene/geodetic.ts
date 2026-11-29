import { MathUtils, Matrix4 } from 'three'
import { WGS84_ELLIPSOID } from '3d-tiles-renderer/three'

import type { GeodeticAnchor } from '@s4wave/sdk/scene/scene.pb.js'

// anchorMatrix maps an anchored root frame's coordinates to Earth-centered,
// Earth-fixed (ECEF) coordinates on the WGS84 ellipsoid, in meters.
//
// The root frame is glTF Y-up: +X east, +Y up, and -Z along the heading. The
// matrix is ENU(lat, lon, h) · Rz(-heading) · Rx(+90°): Rx turns the Y-up
// frame into the East-North-Up frame with -Z pointing north, and Rz turns
// that bearing clockwise, seen from above, by the heading. A frame below the
// root reaches ECEF as anchorMatrix(anchor) times its pose in the root.
export function anchorMatrix(anchor: GeodeticAnchor): Matrix4 {
  const enu = WGS84_ELLIPSOID.getEastNorthUpFrame(
    MathUtils.degToRad(anchor.latitude ?? 0),
    MathUtils.degToRad(anchor.longitude ?? 0),
    anchor.height ?? 0,
    new Matrix4(),
  )
  return enu
    .multiply(
      new Matrix4().makeRotationZ(-MathUtils.degToRad(anchor.heading ?? 0)),
    )
    .multiply(new Matrix4().makeRotationX(Math.PI / 2))
}
