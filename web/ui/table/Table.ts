// Table is a public @s4wave/web module path. Plugins built against
// earlier releases import these names from it at runtime, so it re-exports
// the components with the hooks and helpers split out of them; the components
// live in Table.component.tsx so that module stays a Fast Refresh boundary.
// The cell and filter chips that compose with a Table re-export here too,
// because the bundle serves this module and not their own.
// scripts/check-web-export-surface.ts guards the surface.

export * from './Table.component.js'
export * from './StatusChip.js'
export * from './TableFilters.js'
export * from './TagList.js'
export type { ChipTone } from './tones.js'
export { columnSteps, sortedColumn, tableSteps } from './table-utils.js'
