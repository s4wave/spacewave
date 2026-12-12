import { cn } from '@s4wave/web/style/utils.js'

// labelWidth is the label column: viewer-fact-label, widening to
// viewer-fact-label-roomy from 28rem of the list's own width, so a list in a
// side column or popover keeps the narrow label in a wide pane.
const labelWidth =
  '[--fact-label:var(--spacing-viewer-fact-label)] @min-[28rem]/facts:[--fact-label:var(--spacing-viewer-fact-label-roomy)]'

// factGrid lays a row out in the label, value and control columns, the label
// as wide as labelWidth sets. A placeholder row inside a FactList, such as a
// loading skeleton, uses it to keep the facts' columns.
export const factGrid = cn(
  'grid grid-cols-[var(--fact-label)_minmax(0,1fr)_auto] gap-x-2',
  labelWidth,
)
