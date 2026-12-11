export type ViewerTrustTier =
  | 'builtin'
  | 'personal-plugin-space'
  | 'space-local-private'
  | 'space-shared-untrusted'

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
  builtin: 3,
}

/**
 * evaluateViewerSandboxPolicy enforces D1: built-ins, personal plugin library
 * Spaces, and private single-user Space-local plugins mount inline; shared
 * multi-user Space plugins require explicit approval and a strict opaque-origin
 * iframe sandbox bridged over MessagePort.
 */
export function evaluateViewerSandboxPolicy(
  provenance: ViewerProvenance | undefined,
): SandboxPolicyDecision {
  const tier: ViewerTrustTier = provenance?.tier ?? 'builtin'
  if (tier !== 'space-shared-untrusted') {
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

    const aRank = TIER_RANK[a.provenance?.tier ?? 'builtin']
    const bRank = TIER_RANK[b.provenance?.tier ?? 'builtin']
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
