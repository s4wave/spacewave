import { useCallback, useState } from 'react'
import { LuChevronDown, LuChevronRight } from 'react-icons/lu'
import { ViewerSectionHeading } from '@s4wave/web/object/ViewerNotice.js'
import { cn } from '@s4wave/web/style/utils.js'
import {
  FileStatusCode,
  type StatusEntry,
} from '@s4wave/sdk/git/worktree.pb.js'

import { FileChange, type FileChangeSources } from './FileChange.js'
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
  // sources hold the file before and after its change.
  sources: FileChangeSources
}

// StatusSection renders a collapsible section of file status entries under a
// shared section heading with its count. Each file's letter reads as a word on
// hover, and its name opens what changed in it.
export function StatusSection({
  title,
  entries,
  statusField,
  actionLabel,
  onAction,
  onFileClick,
  sources,
}: StatusSectionProps) {
  const [collapsed, setCollapsed] = useState(false)
  const [openPath, setOpenPath] = useState<string | null>(null)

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
            const open = openPath === path

            return (
              <div key={path}>
                <div className="flex min-w-0 items-center gap-2 px-3 py-0.5 hover:bg-white/[0.03]">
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
                    aria-expanded={open}
                    className="text-foreground flex min-w-0 flex-1 items-center gap-1.5 py-1 text-left text-xs"
                    onClick={() => setOpenPath(open ? null : path)}
                  >
                    {open ? (
                      <LuChevronDown
                        aria-hidden
                        className="text-foreground-alt size-3.5 shrink-0"
                      />
                    ) : (
                      <LuChevronRight
                        aria-hidden
                        className="text-foreground-alt size-3.5 shrink-0"
                      />
                    )}
                    <span className="min-w-0 truncate">{path}</span>
                  </button>
                  <button
                    type="button"
                    aria-label={`${actionLabel} ${path}`}
                    className="text-brand hover:text-brand/80 shrink-0 py-1 text-xs"
                    onClick={() => onAction([path])}
                  >
                    {actionLabel}
                  </button>
                </div>
                {open && (
                  <FileChange
                    {...sources}
                    path={path}
                    code={code}
                    onOpen={
                      onFileClick && code !== FileStatusCode.DELETED
                        ? () => onFileClick(path)
                        : undefined
                    }
                  />
                )}
              </div>
            )
          })}
        </div>
      )}
    </section>
  )
}
