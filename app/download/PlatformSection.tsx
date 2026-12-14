import { ArchTile } from './ArchTile.js'
import { osHeadings } from './download-copy.js'
import type { DownloadEntry, DownloadOS } from './manifest.js'

interface PlatformSectionProps {
  os: DownloadOS
  entries: readonly DownloadEntry[]
}

// PlatformSection groups per-architecture download tiles under a single OS
// heading, one column on a phone and two on a wider page.
export function PlatformSection({ os, entries }: PlatformSectionProps) {
  return (
    <section className="flex min-w-0 flex-col gap-4">
      <h2 className="text-foreground text-2xl font-semibold select-none @lg:text-3xl">
        {osHeadings[os]}
      </h2>
      <div className="grid min-w-0 grid-cols-1 gap-4 @lg:grid-cols-2">
        {entries.map((entry) => (
          <ArchTile key={entry.filename} entry={entry} />
        ))}
      </div>
    </section>
  )
}
