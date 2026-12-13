// FloatingWindow is a public @s4wave/web module path. Plugins built against
// earlier releases import these names from it at runtime, so it re-exports
// the components with the hooks and helpers split out of them; the components
// live in FloatingWindow.component.tsx so that module stays a Fast Refresh boundary.
// scripts/check-web-export-surface.ts guards the surface.

export * from './FloatingWindow.component.js'
export {
  DEFAULT_FLOATING_WINDOW_POSITION,
  DEFAULT_FLOATING_WINDOW_SIZE,
  DEFAULT_FLOATING_WINDOW_STATE,
  useFloatingWindowManager,
} from './floating-window-context.js'
