import {
  DiagnosticCode,
  DiagnosticSeverity,
  type Diagnostic,
} from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'

/** diagnosticRank orders severities so errors read first. */
function diagnosticRank(d: Diagnostic): number {
  switch (d.severity) {
    case DiagnosticSeverity.ERROR:
      return 0
    case DiagnosticSeverity.WARNING:
      return 1
    case DiagnosticSeverity.INFO:
      return 2
    default:
      return 3
  }
}

/**
 * sortDiagnostics returns the diagnostics errors first, then warnings, then
 * notes, each group in the Worker's order.
 */
export function sortDiagnostics(list: readonly Diagnostic[]): Diagnostic[] {
  return list
    .map((d, i) => ({ d, i }))
    .sort((a, b) => diagnosticRank(a.d) - diagnosticRank(b.d) || a.i - b.i)
    .map(({ d }) => d)
}

/** severityLabel names a diagnostic's severity. */
export function severityLabel(d: Diagnostic): string {
  switch (d.severity) {
    case DiagnosticSeverity.ERROR:
      return 'Error'
    case DiagnosticSeverity.WARNING:
      return 'Warning'
    default:
      return 'Note'
  }
}

/**
 * diagnosticTitle states what a diagnostic is about when the Worker sent no
 * message, from its code and subject.
 */
export function diagnosticTitle(d: Diagnostic): string {
  if (d.message) return d.message
  const what = d.symbolName || d.layerName || ''
  switch (d.code) {
    case DiagnosticCode.BLOCKED_BY_DEPENDENCY:
      return `${what} is blocked by its dependencies`
    case DiagnosticCode.SHADOWED:
      return `${what} is replaced by a later layer`
    case DiagnosticCode.CHOICE_CONFLICT:
      return `${what} conflicts with another option of its choice`
    case DiagnosticCode.UNKNOWN_SYMBOL:
      return `${what} is not in this source`
    case DiagnosticCode.INVALID_VALUE:
      return `${what} has a value its type does not allow`
    case DiagnosticCode.ROUNDTRIP_DIGEST_MISMATCH:
      return 'The saved fragment does not reproduce the resolved configuration'
    case DiagnosticCode.DEPENDENCY_CYCLE:
      return 'The layers depend on each other in a cycle'
    case DiagnosticCode.MISSING_LAYER:
      return `Layer ${what} is not in the pinned source`
    case DiagnosticCode.CONFLICTING_EDIT:
      return `${what} was changed by someone else`
    case DiagnosticCode.STALE_REVISION:
      return 'The resolution is for an older draft'
    case DiagnosticCode.TRANSITIVE_CHANGE:
      return `${what} changes because another option pulls it in`
    case DiagnosticCode.DROPPED_OPTION:
      return `${what} is dropped from the resolved configuration`
    case DiagnosticCode.LAYER_OVERRIDE_OVERLAP:
      return `${what} is set by more than one layer`
    default:
      return what || 'The Worker reported a problem'
  }
}

/**
 * diagnosticDetail is the diagnostic's second line: the cycle of layers, the
 * blocking expression or the unmet prerequisites, or empty.
 */
export function diagnosticDetail(d: Diagnostic): string {
  const cycle = d.cyclePath ?? []
  if (cycle.length > 0) return cycle.join(' → ')
  if (d.blockingExpr) return `Needs ${d.blockingExpr}`
  const unmet = (d.prerequisites ?? []).filter((p) => !(p.satisfied ?? false))
  if (unmet.length > 0) {
    return `Needs ${unmet.map((p) => `${p.symbolName}=${p.requiredValue}`).join(', ')}`
  }
  return ''
}
