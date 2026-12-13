// ObjectLink is a public @s4wave/web module path. Plugins built against
// earlier releases import these names from it at runtime, so it re-exports
// the components with the hooks and helpers split out of them; the components
// live in ObjectLink.component.tsx so that module stays a Fast Refresh boundary.
// scripts/check-web-export-surface.ts guards the surface.

export * from './ObjectLink.component.js'
export {
  createObjectLinkAddTabRequest,
  createObjectLinkObjectInfo,
  objectLinkDisplayLabel,
  objectLinkTabId,
  useOpenObject,
} from './object-link-utils.js'
