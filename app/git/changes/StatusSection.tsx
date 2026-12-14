import { useCallback, useState } from 'react'
import { LuChevronDown, LuChevronRight } from 'react-icons/lu'
import { ViewerSectionHeading } from '@s4wave/web/object/ViewerNotice.js'
import { cn } from '@s4wave/web/style/utils.js'
import {
  FileStatusCode,
  type StatusEntry,
} from '@s4wave/sdk/git/worktree.pb.js'

import {
  statusCodeToColor,
  statusCodeToLabel,
  statusCodeToLetter,
} from './status-code-utils.js'

// StatusSectionProps are props for the StatusSection component.
export interface StatusSectionProps {
  title: string
  entries: StatusEntry[]
  statusField: 'staging' | 'worktree'
  actionLabel: string
  onAction: (paths: string[]) => void
  onFileClick?: (path: string) => void
}

// StatusSection renders a collapsible section of file status entries under a
// shared section heading with its count. Each file's letter reads as a word on
// hover, and its action shows on touch, where there is no hover.
export function StatusSection({
  title,
  entries,
  statusField,
  actionLabel,
  onAction,
  onFileClick,
}: StatusSectionProps) {
  const [collapsed, setCollapsed] = useState(false)

  const toggle = useCallback(() => {
    setCollapsed((v) => !v)
  }, [])

  if (entries.length === 0) return null

  return (
    <section className="border-foreground/8 border-b">
      <ViewerSectionHeading ruled={false} inset="none">
        <button
          type="button"
          aria-expanded={!collapsed}
          className="flex h-full w-full min-w-0 items-center gap-1.5 px-3 text-left hover:bg-white/[0.03]"
          onClick={toggle}
        >
          {collapsed ? (
            <LuChevronRight aria-hidden className="shrink-0" />
          ) : (
            <LuChevronDown aria-hidden className="shrink-0" />
          )}
          <span className="min-w-0 truncate">{title}</span>
          <span className="text-foreground-alt/70 font-normal tabular-nums">
            {entries.length}
          </span>
        </button>
      </ViewerSectionHeading>
      {!collapsed && (
        <div className="pb-1">
          {entries.map((entry) => {
            const path = entry.filePath ?? ''
            const code =
              statusField === 'staging'
                ? (entry.stagingStatus ?? FileStatusCode.UNMODIFIED)
                : (entry.worktreeStatus ?? FileStatusCode.UNMODIFIED)
            const label = statusCodeToLabel(code)

            return (
              <div
                key={path}
                className="group flex min-w-0 items-center gap-2 px-3 py-0.5 hover:bg-white/[0.03]"
              >
                <span
                  title={label}
                  aria-label={label}
                  className={cn(
                    'w-4 shrink-0 text-center font-mono text-xs font-medium',
                    statusCodeToColor(code),
                  )}
                >
                  {statusCodeToLetter(code)}
                </span>
                <button
                  type="button"
                  title={path}
                  className="text-foreground min-w-0 flex-1 truncate py-1 text-left text-xs"
                  onClick={() => onFileClick?.(path)}
                >
                  {path}
                </button>
                <button
                  type="button"
                  aria-label={`${actionLabel} ${path}`}
                  className="text-brand hover:text-brand/80 shrink-0 py-1 text-xs opacity-0 transition-opacity group-focus-within:opacity-100 group-hover:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100"
                  onClick={() => onAction([path])}
                >
                  {actionLabel}
                </button>
              </div>
            )
          })}
        </div>
      )}
    </section>
  )
}
