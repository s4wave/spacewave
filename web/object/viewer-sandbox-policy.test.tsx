import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'

import { SandboxedViewerFrame } from './SandboxedViewerFrame.js'
import {
  dispatchIframeBridgeRequest,
  evaluateViewerSandboxPolicy,
  rankViewersByPrecedence,
  STRICT_VIEWER_IFRAME_SANDBOX,
  type IframeBridgeHandler,
} from './viewer-sandbox-policy.js'

describe('ViewerSandboxPolicy and deterministic ViewerRegistry precedence', () => {
  it('mounts private Space-local plugins inline and gates shared multi-user plugins on approval + strict iframe sandbox', () => {
    expect(
      evaluateViewerSandboxPolicy({
        tier: 'space-local-private',
        pluginId: 'hemi/dj',
      }),
    ).toEqual({
      mode: 'trusted-inline',
      sandboxAttr: '',
      allowOriginAccess: true,
    })

    const unapproved = evaluateViewerSandboxPolicy({
      tier: 'space-shared-untrusted',
      pluginId: 'teammate/tool',
      approved: false,
    })
    expect(unapproved.mode).toBe('awaiting-approval')
    expect(unapproved.allowOriginAccess).toBe(false)

    const approved = evaluateViewerSandboxPolicy({
      tier: 'space-shared-untrusted',
      pluginId: 'teammate/tool',
      approved: true,
    })
    expect(approved.mode).toBe('iframe-sandbox')
    expect(approved.allowOriginAccess).toBe(false)
    expect(approved.sandboxAttr).toBe(STRICT_VIEWER_IFRAME_SANDBOX)
    expect(approved.sandboxAttr).not.toContain('allow-same-origin')
    expect(approved.sandboxAttr).not.toContain('allow-top-navigation')
  })

  it('ranks viewers deterministically: explicit tab -> Space-local -> personal plugin Space -> built-in', () => {
    const shuffled = [
      {
        componentID: 'builtin.viewer',
        provenance: { tier: 'builtin' as const },
      },
      {
        componentID: 'personal.viewer',
        provenance: { tier: 'personal-plugin-space' as const },
      },
      {
        componentID: 'space.viewer',
        provenance: { tier: 'space-local-private' as const },
      },
      {
        componentID: 'explicit.viewer',
        provenance: { tier: 'builtin' as const },
      },
    ]

    const ranked = rankViewersByPrecedence(shuffled, 'explicit.viewer')
    expect(ranked.map((v) => v.componentID)).toEqual([
      'explicit.viewer',
      'space.viewer',
      'personal.viewer',
      'builtin.viewer',
    ])
  })

  it('dispatches only allowlisted RPC methods across the iframe bridge', async () => {
    const allowlist = new Map<string, IframeBridgeHandler>([
      ['app.query', async () => ({ track: 'Opening Groove' })],
    ])

    const ok = await dispatchIframeBridgeRequest(
      { id: '1', method: 'app.query' },
      allowlist,
    )
    expect(ok).toEqual({ id: '1', result: { track: 'Opening Groove' } })

    const denied = await dispatchIframeBridgeRequest(
      { id: '2', method: 'space.readSecrets' },
      allowlist,
    )
    expect(denied.error).toContain('unauthorized viewer RPC method')
  })

  it('renders approval gate before approval and strict sandboxed iframe after approval', () => {
    const gateHtml = renderToStaticMarkup(
      <SandboxedViewerFrame
        title="Shared Tool"
        scriptUrl="https://example.invalid/viewer.html"
        provenance={{
          tier: 'space-shared-untrusted',
          pluginId: 'teammate/tool',
          approved: false,
        }}
      />,
    )
    expect(gateHtml).toContain('Approve shared Space viewer before running')
    expect(gateHtml).not.toContain('<iframe')

    const frameHtml = renderToStaticMarkup(
      <SandboxedViewerFrame
        title="Shared Tool"
        scriptUrl="https://example.invalid/viewer.html"
        provenance={{
          tier: 'space-shared-untrusted',
          pluginId: 'teammate/tool',
          approved: true,
        }}
      />,
    )
    expect(frameHtml).toContain('<iframe')
    expect(frameHtml).toContain('sandbox="allow-scripts"')
    expect(frameHtml).not.toContain('allow-same-origin')
  })
})
