type ViewerTrustTier =
  | 'builtin'
  | 'loaded-plugin'
  | 'personal-plugin-space'
  | 'space-local-private'
  | 'space-shared-untrusted'

/**
 * ViewerProvenance says where a viewer's code came from. builtin is code in the
 * app's own bundle. loaded-plugin is code from a plugin this device loaded:
 * the plugin host starts only a plugin of the signed release, a build the
 * person approved on this device, or a development build's own plugins. A
 * loaded plugin is trusted with the app's access.
 */
export interface ViewerProvenance {
  tier: ViewerTrustTier
  pluginId?: string
  approved?: boolean
}

export interface SandboxPolicyDecision {
  mode: 'trusted-inline' | 'iframe-sandbox' | 'awaiting-approval'
  sandboxAttr: string
  allowOriginAccess: boolean
}

export interface RankedViewerCandidate {
  componentID: string
  defaultForType?: boolean
  provenance?: ViewerProvenance
}

export interface IframeBridgeRequest {
  id: string
  method: string
  params?: unknown
}

export interface IframeBridgeResponse {
  id: string
  result?: unknown
  error?: string
}

// IframeBridgeHandler answers one bridge request. The dispatcher awaits the
// result, so a handler may return a value or a Promise of one.
export type IframeBridgeHandler = (params: unknown) => unknown

// Strict sandbox attribute: allows script execution inside an opaque origin
// while blocking parent DOM, cookies, localStorage, and top-level navigation.
export const STRICT_VIEWER_IFRAME_SANDBOX = 'allow-scripts'

const TIER_RANK: Record<ViewerTrustTier, number> = {
  'space-local-private': 1,
  'space-shared-untrusted': 1,
  'personal-plugin-space': 2,
  'loaded-plugin': 3,
  builtin: 3,
}

// UNKNOWN_TIER_RANK sorts a viewer that names no known tier after the others.
const UNKNOWN_TIER_RANK = 4

// tierRank returns the precedence of a viewer's tier, lowest first. The tier
// can hold any value at run time.
function tierRank(provenance: ViewerProvenance | undefined): number {
  const ranks: Partial<Record<string, number>> = TIER_RANK
  return ranks[provenance?.tier ?? ''] ?? UNKNOWN_TIER_RANK
}

// INLINE_TIERS are the tiers trusted to run in the app's page.
const INLINE_TIERS: ReadonlySet<ViewerTrustTier> = new Set([
  'builtin',
  'loaded-plugin',
  'personal-plugin-space',
  'space-local-private',
])

/**
 * BUILTIN_VIEWER is the provenance of a viewer in the app's own bundle. The
 * app's catalog names it on each entry; nothing infers it.
 */
export const BUILTIN_VIEWER: ViewerProvenance = { tier: 'builtin' }

/** UNTRUSTED_VIEWER is the provenance of a viewer that names none. */
export const UNTRUSTED_VIEWER: ViewerProvenance = {
  tier: 'space-shared-untrusted',
}

/**
 * evaluateViewerSandboxPolicy decides how a viewer mounts. Only a viewer that
 * names a trusted tier mounts in the app's page. Any other viewer, including
 * one without provenance, needs approval and runs in a strict opaque-origin
 * iframe.
 */
export function evaluateViewerSandboxPolicy(
  provenance: ViewerProvenance | undefined,
): SandboxPolicyDecision {
  if (provenance && INLINE_TIERS.has(provenance.tier)) {
    return {
      mode: 'trusted-inline',
      sandboxAttr: '',
      allowOriginAccess: true,
    }
  }
  if (!provenance?.approved) {
    return {
      mode: 'awaiting-approval',
      sandboxAttr: STRICT_VIEWER_IFRAME_SANDBOX,
      allowOriginAccess: false,
    }
  }
  return {
    mode: 'iframe-sandbox',
    sandboxAttr: STRICT_VIEWER_IFRAME_SANDBOX,
    allowOriginAccess: false,
  }
}

/**
 * rankViewersByPrecedence orders candidate viewers deterministically:
 * 1. Explicit tab componentID
 * 2. Space-local plugin
 * 3. Personal always-mounted plugin Space
 * 4. Built-in viewer
 * 5. Viewer without provenance or with an unknown tier
 * Ties break by defaultForType, then lexicographical componentID.
 */
export function rankViewersByPrecedence<T extends RankedViewerCandidate>(
  viewers: readonly T[],
  preferredComponentID?: string,
): T[] {
  return [...viewers].sort((a, b) => {
    const aPreferred =
      preferredComponentID && a.componentID === preferredComponentID ? 0 : 1
    const bPreferred =
      preferredComponentID && b.componentID === preferredComponentID ? 0 : 1
    if (aPreferred !== bPreferred) return aPreferred - bPreferred

    const aRank = tierRank(a.provenance)
    const bRank = tierRank(b.provenance)
    if (aRank !== bRank) return aRank - bRank

    const aDefault = a.defaultForType ? 0 : 1
    const bDefault = b.defaultForType ? 0 : 1
    if (aDefault !== bDefault) return aDefault - bDefault

    return a.componentID.localeCompare(b.componentID)
  })
}

/**
 * dispatchIframeBridgeRequest executes only methods present in the explicit
 * capability allowlist, returning a structured error for any other RPC.
 */
export async function dispatchIframeBridgeRequest(
  req: IframeBridgeRequest,
  allowlist: ReadonlyMap<string, IframeBridgeHandler>,
): Promise<IframeBridgeResponse> {
  const handler = allowlist.get(req.method)
  if (!handler) {
    return {
      id: req.id,
      error: `unauthorized viewer RPC method: ${req.method}`,
    }
  }
  try {
    const result = await handler(req.params)
    return { id: req.id, result }
  } catch (err) {
    return {
      id: req.id,
      error: err instanceof Error ? err.message : String(err),
    }
  }
}
