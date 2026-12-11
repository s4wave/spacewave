import { ArchTile } from './ArchTile.js'
import type { DownloadEntry, DownloadOS } from './manifest.js'

interface PlatformSectionProps {
  os: DownloadOS
  entries: readonly DownloadEntry[]
}

const OS_HEADINGS: Record<DownloadOS, string> = {
  macos: 'macOS',
  windows: 'Windows',
  linux: 'Linux',
}

// PlatformSection groups per-architecture download tiles under a single OS
// heading.
export function PlatformSection({ os, entries }: PlatformSectionProps) {
  const heading = OS_HEADINGS[os]

  return (
    <section className="flex flex-col gap-4">
      <h2 className="text-foreground text-2xl font-semibold select-none @lg:text-3xl">
        {heading}
      </h2>
      <div className="grid gap-4 @lg:grid-cols-2">
        {entries.map((entry) => (
          <ArchTile key={entry.filename} entry={entry} />
        ))}
      </div>
    </section>
  )
}
