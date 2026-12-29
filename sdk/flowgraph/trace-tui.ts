import type { FlowgraphNodeTrace } from './trace.js'

/**
 * formatFlowgraphTracesTui renders canonical FlowgraphNodeTrace values for
 * terminal UI surfaces so TUI, CLI, web, and SDK code-mode present identical
 * identities, unmet requirements, evidence, first missing links, and 403/503
 * action denials.
 */
export function formatFlowgraphTracesTui(
  traces: readonly FlowgraphNodeTrace[],
): string {
  if (traces.length === 0) {
    return 'No authorized Flowgraph matches found.\n'
  }
  const sections: string[] = []
  for (const tr of traces) {
    const lines: string[] = []
    if (tr.objectKey) lines.push(`Object:             ${tr.objectKey}`)
    lines.push(`Flowgraph:          ${tr.flowgraphKey}`)
    lines.push(`Node:               ${tr.nodeId}`)
    lines.push(`Type:               ${tr.nodeType}`)
    lines.push(`Revision:           ${tr.revision.toString()}`)
    lines.push(`State:              ${tr.state}`)
    lines.push(
      `Owner:              ${tr.ownership.owner} (edit via ${tr.ownership.editableVia})`,
    )
    if (tr.firstMissingLink) {
      lines.push(
        `First missing link: ${tr.firstMissingLink.stage} @ ${tr.firstMissingLink.source}: ${tr.firstMissingLink.detail}`,
      )
    }
    if (tr.unmetRequirements.length > 0) {
      lines.push(`Unmet requirements: ${tr.unmetRequirements.join('; ')}`)
    }
    if (tr.evidence.length > 0) {
      lines.push(`Evidence:           ${tr.evidence.join('; ')}`)
    }
    lines.push('Actions:')
    for (const act of tr.actions) {
      const status = act.allowed
        ? 'allowed'
        : `denied (${act.deniedCode ?? 403})`
      const detail = act.deniedReason ? ` - ${act.deniedReason}` : ''
      lines.push(`  ${act.action}: ${status}${detail}`)
    }
    sections.push(lines.join('\n'))
  }
  return `${sections.join('\n\n')}\n`
}
