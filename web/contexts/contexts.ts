// contexts is a public @s4wave/web module path. Plugins built against
// earlier releases import these names from it at runtime, so it keeps
// re-exporting them; scripts/check-web-export-surface.ts guards the surface.

export {
  ProviderContext,
  RootContext,
  SessionRouteContext,
  SharedObjectBodyContext,
  SharedObjectContext,
  SpaceContentsContext,
  SpaceContext,
  useSessionNavigate,
} from './resource-contexts.js'
export { SessionContext } from './SessionContext.js'
export { SessionIndexContext, useSessionIndex } from './SessionIndexContext.js'
