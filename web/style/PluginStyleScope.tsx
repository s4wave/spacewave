/* oxlint-disable shadcn/no-inline-styles -- @scope never styles the scope root itself, and PluginStyleScope hoists the scoped <style> tag */
import type { ComponentType, CSSProperties, ReactNode } from 'react'

export interface PluginStyleScopeOptions {
  /** Attribute name marking the plugin root and its portaled overlays (e.g. 'data-glados'). */
  scopeAttr: `data-${string}`
  /** Inlined scoped CSS text for this plugin build. */
  css: string
  /** React <style precedence> bucket name (defaults to scopeAttr). */
  precedence?: string
}

export interface PluginStyleScope {
  /** Attribute spread onto ViewerRoot and any portaled menus/dialogs. */
  viewerScope: Readonly<Record<string, ''>>
  /** Content-hashed style href preventing version-skew stylesheet collisions. */
  sheetHref: string
  /** Root wrapper that loads the scoped stylesheet once and establishes the pane size container. */
  ViewerRoot: ComponentType<{ children: ReactNode }>
  /** Wraps a viewer component in ViewerRoot across all render states. */
  withViewerRoot: <P extends object>(
    Viewer: ComponentType<P>,
  ) => ComponentType<P>
}

// hashStyleText computes an FNV-1a content hash so a newer plugin build mounts
// its own stylesheet instead of colliding with an older build's <style href>.
export function hashStyleText(prefix: string, text: string): string {
  let hash = 0x811c9dc5
  for (let i = 0; i < text.length; i++) {
    hash = Math.imul(hash ^ text.charCodeAt(i), 0x01000193)
  }
  return `${prefix}-${(hash >>> 0).toString(36)}`
}

// rootStyle lays out the scope root itself and establishes the shared named
// "pane" size container on both axes. A CSS @scope rule never styles the scope
// root element itself, so its flex/container properties are set inline.
const rootStyle: CSSProperties = {
  containerName: 'pane',
  containerType: 'size',
  display: 'flex',
  flexDirection: 'column',
  width: '100%',
  height: '100%',
}

/**
 * createPluginStyleScope builds a shared PluginStyleScope (promoted from
 * GLaDOS's ViewerRoot pattern) that isolates an in-page plugin's scoped CSS,
 * supports Radix portals via viewerScope, and exposes the shared "pane" size
 * container.
 */
export function createPluginStyleScope({
  scopeAttr,
  css,
  precedence = scopeAttr,
}: PluginStyleScopeOptions): PluginStyleScope {
  const viewerScope = Object.freeze({ [scopeAttr]: '' }) as Readonly<
    Record<string, ''>
  >
  const sheetHref = hashStyleText(scopeAttr, css)

  function ViewerRoot({ children }: { children: ReactNode }) {
    return (
      <div {...viewerScope} style={rootStyle}>
        <style href={sheetHref} precedence={precedence}>
          {css}
        </style>
        {children}
      </div>
    )
  }
  ViewerRoot.displayName = `ViewerRoot(${scopeAttr})`

  function withViewerRoot<P extends object>(
    Viewer: ComponentType<P>,
  ): ComponentType<P> {
    function RootedViewer(props: P) {
      return (
        <ViewerRoot>
          <Viewer {...props} />
        </ViewerRoot>
      )
    }
    RootedViewer.displayName = `ViewerRoot(${Viewer.displayName ?? Viewer.name})`
    return RootedViewer
  }

  return { viewerScope, sheetHref, ViewerRoot, withViewerRoot }
}
