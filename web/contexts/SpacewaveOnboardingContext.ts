// SpacewaveOnboardingContext is a public @s4wave/web module path. Plugins built against
// earlier releases import these names from it at runtime, so it re-exports
// the components with the hooks and helpers split out of them; the components
// live in SpacewaveOnboardingContext.component.tsx so that module stays a Fast Refresh boundary.
// scripts/check-web-export-surface.ts guards the surface.

export * from './SpacewaveOnboardingContext.component.js'
export { SpacewaveOnboardingContext } from './spacewave-onboarding-context.js'
