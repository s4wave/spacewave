import { LuDownload } from 'react-icons/lu'

import { ExternalLink } from '@s4wave/app/landing/ExternalLink.js'
import { cn } from '@s4wave/web/style/utils.js'

import { noDetectedBuild, primaryDownloadLabel } from './download-copy.js'
import type { DownloadEntry } from './manifest.js'

interface PrimaryDownloadButtonProps {
  entry: DownloadEntry | null
  releaseLabel?: string
}

// PrimaryDownloadButton renders the main download press for the detected
// computer, with the file it downloads under it. When detection missed or
// the detected system has no build, it asks the owner to choose below. The
// press and file name wrap instead of passing a phone-width page's edge.
export function PrimaryDownloadButton({
  entry,
  releaseLabel,
}: PrimaryDownloadButtonProps) {
  if (!entry) {
    return (
      <p className="text-foreground-alt max-w-prose text-center text-base select-none @lg:text-lg">
        {noDetectedBuild}
      </p>
    )
  }

  return (
    <div className="flex max-w-full flex-col items-center gap-2">
      <ExternalLink
        href={entry.url}
        download
        className={cn(
          'border-brand/40 bg-brand/10 text-foreground hover:border-brand/60 hover:bg-brand/15',
          'inline-flex max-w-full cursor-pointer items-center gap-3 rounded-lg border px-6 py-3 text-base font-semibold select-none',
          'transition-all duration-300 hover:-translate-y-0.5 hover:no-underline @lg:text-lg',
        )}
      >
        <LuDownload className="size-5 shrink-0" />
        <span className="min-w-0 break-words">
          {primaryDownloadLabel(entry, releaseLabel)}
        </span>
      </ExternalLink>
      <span className="text-foreground-alt max-w-full text-center font-mono text-xs break-all select-none">
        {entry.filename}
      </span>
    </div>
  )
}
