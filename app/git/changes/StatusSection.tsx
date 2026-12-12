import { useCallback, useState } from 'react'
import { LuChevronDown, LuChevronRight } from 'react-icons/lu'
import { cn } from '@s4wave/web/style/utils.js'
import {
  FileStatusCode,
  type StatusEntry,
} from '@s4wave/sdk/git/worktree.pb.js'

import { statusCodeToColor, statusCodeToLetter } from './status-code-utils.js'

// StatusSectionProps are props for the StatusSection component.
export interface StatusSectionProps {
  title: string
  entries: StatusEntry[]
  statusField: 'staging' | 'worktree'
  actionLabel: string
  onAction: (paths: string[]) => void
  onFileClick?: (path: string) => void
}

// StatusSection renders a collapsible section of file status entries.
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
    <div className="border-foreground/8 border-b">
      <button
        type="button"
        className="text-foreground flex w-full items-center gap-2 px-3 py-1.5 text-xs font-medium select-none hover:bg-white/[0.03]"
        onClick={toggle}
      >
        {collapsed ? (
          <LuChevronRight aria-hidden className="size-4 shrink-0" />
        ) : (
          <LuChevronDown aria-hidden className="size-4 shrink-0" />
        )}
        <span>
          {title} ({entries.length})
        </span>
      </button>
      {!collapsed && (
        <div className="pb-1">
          {entries.map((entry) => {
            const path = entry.filePath ?? ''
            const code =
              statusField === 'staging'
                ? (entry.stagingStatus ?? FileStatusCode.UNMODIFIED)
                : (entry.worktreeStatus ?? FileStatusCode.UNMODIFIED)
            const letter = statusCodeToLetter(code)
            const color = statusCodeToColor(code)

            return (
              <div
                key={path}
                className="group flex items-center gap-2 px-3 py-0.5 hover:bg-white/[0.03]"
              >
                <span
                  className={cn(
                    'w-4 shrink-0 text-center font-mono text-xs font-medium',
                    color,
                  )}
                >
                  {letter}
                </span>
                <button
                  type="button"
                  className="text-foreground min-w-0 flex-1 truncate py-1 text-left text-xs"
                  onClick={() => onFileClick?.(path)}
                >
                  {path}
                </button>
                <button
                  type="button"
                  className="text-brand hover:text-brand/80 shrink-0 py-1 text-xs opacity-0 transition-opacity group-focus-within:opacity-100 group-hover:opacity-100"
                  onClick={() => onAction([path])}
                >
                  {actionLabel}
                </button>
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}
