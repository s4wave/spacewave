import { LuCircleAlert, LuInfo, LuTriangleAlert } from 'react-icons/lu'

import {
  DiagnosticSeverity,
  type Diagnostic,
} from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'
import { cn } from '@s4wave/web/style/utils.js'

import {
  diagnosticDetail,
  diagnosticTitle,
  severityLabel,
  sortDiagnostics,
} from './kconfig-diagnostics.js'

/** KconfigDiagnosticsProps lists the diagnostics a Worker reported. */
export interface KconfigDiagnosticsProps {
  diagnostics: readonly Diagnostic[]
  // label names the list for assistive technology.
  label: string
  // onSelect opens the option a diagnostic names, when the list offers it.
  onSelect?: (symbolName: string) => void
}

/**
 * KconfigDiagnostics lists diagnostics errors first, each with its severity
 * icon, its statement and a second line with the cycle, blocking expression or
 * unmet prerequisites. It draws nothing for an empty list.
 */
export function KconfigDiagnostics({
  diagnostics,
  label,
  onSelect,
}: KconfigDiagnosticsProps) {
  if (diagnostics.length === 0) return null
  return (
    <ul aria-label={label} className="flex flex-col gap-1">
      {sortDiagnostics(diagnostics).map((d) => {
        const detail = diagnosticDetail(d)
        const error = d.severity === DiagnosticSeverity.ERROR
        const warning = d.severity === DiagnosticSeverity.WARNING
        const Icon = error ? LuCircleAlert : warning ? LuTriangleAlert : LuInfo
        return (
          <li
            key={`${d.code}:${d.symbolName}:${d.layerName}:${d.message}`}
            className="min-h-viewer-row flex items-start gap-2 text-xs"
          >
            <Icon
              aria-label={severityLabel(d)}
              className={cn(
                'mt-0.5 size-3.5 shrink-0',
                error
                  ? 'text-destructive'
                  : warning
                    ? 'text-warning'
                    : 'text-foreground-alt/60',
              )}
            />
            <div className="min-w-0">
              <p className="text-foreground">
                {diagnosticTitle(d)}
                {d.symbolName && onSelect && (
                  <button
                    type="button"
                    onClick={() => onSelect(d.symbolName ?? '')}
                    className="focus-ring text-brand ml-1.5 rounded font-mono hover:underline"
                  >
                    {d.symbolName}
                  </button>
                )}
              </p>
              {detail && (
                <p className="text-foreground-alt/60 font-mono break-words">
                  {detail}
                </p>
              )}
            </div>
          </li>
        )
      })}
    </ul>
  )
}
