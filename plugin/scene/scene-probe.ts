// A browser test reads a drawn Scene through a probe it sets on the page:
// globalThis.__swSceneProbe = {}. The canvas fills the probe while the Scene
// is shown. Only development builds honor it: see isDevBuild.

// ProbeMarker is one drawn marker as the renderer placed it: its world
// position in meters, and its position relative to the camera in 64-bit
// floats and as the GPU receives it, narrowed to 32 bits.
export interface ProbeMarker {
  id: string
  frameKey: string
  world: [number, number, number]
  view: [number, number, number]
  view32: [number, number, number]
}

// SceneProbe is what the canvas puts on the probe.
export interface SceneProbe {
  // markers reads the drawn markers after the last rendered frame.
  markers?: () => ProbeMarker[]
  // captureToDrawn lists, for each rendered frame that moved a live marker,
  // the milliseconds from the newest live pose's capture to the end of that
  // frame's render, on the wall clock. The capture time is the source
  // Device's clock, so it is comparable only when both run on one host.
  captureToDrawn?: number[]
}

// sceneProbe returns the page's probe, or undefined when no test set one or
// the build is a release.
export function sceneProbe(): SceneProbe | undefined {
  if (!isDevBuild()) return undefined
  const probe = (globalThis as { __swSceneProbe?: unknown }).__swSceneProbe
  return typeof probe === 'object' && probe !== null ?
      (probe as SceneProbe)
    : undefined
}

// isDevBuild reports whether the bundler marked this a development build.
// Vite replaces process.env.NODE_ENV with a literal, 'production' in a
// release, which lets the minifier drop the probe. A bundle without that
// define has no process global in the browser, so the read throws and the
// probe stays off.
function isDevBuild(): boolean {
  try {
    return process.env.NODE_ENV !== 'production'
  } catch {
    return false
  }
}
