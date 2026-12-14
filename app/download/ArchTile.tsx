import { LuDownload } from 'react-icons/lu'

import { ExternalLink } from '@s4wave/app/landing/ExternalLink.js'
import { cn } from '@s4wave/web/style/utils.js'

import { archHint } from './download-copy.js'
import type { DownloadEntry } from './manifest.js'

interface ArchTileProps {
  entry: DownloadEntry
}

// ArchTile renders one per-architecture download: the chip, which computers
// it suits, and the file name, wrapped to the tile's width.
export function ArchTile({ entry }: ArchTileProps) {
  const hint = archHint(entry)
  return (
    <ExternalLink
      href={entry.url}
      download
      className={cn(
        'border-foreground/6 bg-background-card/30 hover:border-foreground/12',
        'group flex min-w-0 cursor-pointer flex-col gap-2 rounded-lg border p-5 font-normal hover:no-underline @lg:p-6',
        'transition-all duration-300 hover:-translate-y-0.5',
      )}
    >
      <div className="flex items-center justify-between gap-3">
        <span className="text-foreground group-hover:text-brand min-w-0 text-base font-semibold break-words transition-colors select-none">
          {entry.archLabel}
        </span>
        <LuDownload className="text-foreground-alt group-hover:text-brand size-5 shrink-0 transition-colors" />
      </div>
      {hint && (
        <span className="text-foreground-alt text-sm select-none">{hint}</span>
      )}
      <span className="text-foreground-alt/70 font-mono text-xs break-all select-none">
        {entry.filename}
      </span>
    </ExternalLink>
  )
}
