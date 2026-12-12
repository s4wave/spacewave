import type { QuickstartOption } from './options.js'

// buildQuickstartMetadata generates page metadata for a quickstart option.
export function buildQuickstartMetadata(option: QuickstartOption) {
  return {
    title: `${option.name} - Spacewave`,
    description: option.seoDescription ?? option.description,
    canonicalPath: `/quickstart/${option.id}`,
  }
}
