// spaceRouteCanRenderBody reports whether the Space route can render its body
// instead of the loading screen. The space root, the Space and its world must
// be mounted; the root view also waits for the Space state, while a deep
// object route can render as soon as the world is up.
export function spaceRouteCanRenderBody(
  root: boolean,
  space: boolean,
  spaceWorld: boolean,
  spaceStateReady: boolean,
  objectKey?: string,
): boolean {
  if (!root || !space || !spaceWorld) {
    return false
  }
  if (spaceStateReady) {
    return true
  }
  return !!objectKey
}
