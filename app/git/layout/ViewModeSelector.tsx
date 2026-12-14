import { useMemo } from 'react'
import { cn } from '@s4wave/web/style/utils.js'

import type { ViewMode } from './route.js'

// ViewModeSelectorProps are props for the ViewModeSelector component.
export interface ViewModeSelectorProps {
  mode: ViewMode
  onModeChange: (mode: ViewMode) => void
  hasReadme: boolean
  availableModes?: ViewMode[]
}

// viewModeLabels words each view mode for its tab.
const viewModeLabels: Record<ViewMode, string> = {
  files: 'Files',
  readme: 'README',
  log: 'History',
  commit: 'Commit',
  workdir: 'Working files',
  changes: 'Changes',
}

// ViewModeSelector renders a tab bar for switching content panels. The tabs
// wrap onto a second row in a narrow pane, and the shown one reads as
// pressed.
export function ViewModeSelector({
  mode,
  onModeChange,
  hasReadme,
  availableModes,
}: ViewModeSelectorProps) {
  const tabs = useMemo(() => {
    const modes: ViewMode[] = availableModes ?? ['files', 'readme', 'log']
    return modes.flatMap((m) =>
      m !== 'readme' || hasReadme ? [{ key: m, label: viewModeLabels[m] }] : [],
    )
  }, [availableModes, hasReadme])

  return (
    <div
      role="group"
      aria-label="View"
      className="border-foreground/8 flex min-w-0 flex-wrap items-center gap-0.5 border-b px-2 py-0.5"
    >
      {tabs.map((tab) => (
        <button
          type="button"
          key={tab.key}
          aria-pressed={mode === tab.key}
          className={cn(
            'rounded px-2 py-0.5 text-xs whitespace-nowrap select-none pointer-coarse:py-2',
            mode === tab.key
              ? 'text-foreground bg-white/[0.08] font-medium'
              : 'text-foreground-alt hover:text-foreground hover:bg-white/[0.03]',
          )}
          onClick={() => onModeChange(tab.key)}
        >
          {tab.label}
        </button>
      ))}
    </div>
  )
}
