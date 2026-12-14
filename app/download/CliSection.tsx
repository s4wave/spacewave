import type { ReactNode } from 'react'
import { LuLaptop, LuMonitor, LuServer, LuTerminal } from 'react-icons/lu'

import { ViewerSectionHeading } from '@s4wave/web/object/ViewerNotice.js'

import { ArchTile } from './ArchTile.js'
import { CliInstallSnippet } from './CliInstallSnippet.js'
import { cliIntro, osHeadings } from './download-copy.js'
import type { DownloadEntry, DownloadOS } from './manifest.js'
import { PrimaryDownloadButton } from './PrimaryDownloadButton.js'

interface CliSectionProps {
  primary: DownloadEntry | null
  groups: ReadonlyArray<{ os: DownloadOS; entries: readonly DownloadEntry[] }>
}

// osIcons lead each system's heading in the command-line section.
const osIcons: Record<DownloadOS, ReactNode> = {
  macos: <LuLaptop />,
  windows: <LuMonitor />,
  linux: <LuServer />,
}

// CliSection renders the standalone CLI block on the download pages.
// Layout: heading and intro, platform-aware primary download button,
// then per-OS sub-sections each containing the install snippet and the
// per-arch tile grid.
export function CliSection({ primary, groups }: CliSectionProps) {
  return (
    <section
      id="cli"
      className="flex w-full min-w-0 scroll-mt-24 flex-col gap-8"
      aria-labelledby="cli-heading"
    >
      <header className="flex flex-col gap-2">
        <div className="flex items-center gap-2">
          <LuTerminal className="text-foreground-alt size-5 shrink-0" />
          <h2
            id="cli-heading"
            className="text-foreground text-2xl font-semibold select-none @lg:text-3xl"
          >
            Spacewave CLI
          </h2>
        </div>
        <p className="text-foreground-alt max-w-prose text-sm @lg:text-base">
          {cliIntro}
        </p>
      </header>

      <PrimaryDownloadButton entry={primary} />

      <div className="flex flex-col gap-8">
        {groups.map(({ os, entries }) => (
          <CliPlatformGroup key={os} os={os} entries={entries} />
        ))}
      </div>
    </section>
  )
}

// CliPlatformGroup heads one system's command-line builds with its install
// steps, then lists a tile per chip.
function CliPlatformGroup({
  os,
  entries,
}: {
  os: DownloadOS
  entries: readonly DownloadEntry[]
}) {
  if (entries.length === 0) return null
  const snippetEntry = entries[0]
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <ViewerSectionHeading icon={osIcons[os]} inset="none">
        {osHeadings[os]}
      </ViewerSectionHeading>
      <CliInstallSnippet entry={snippetEntry} />
      <div className="grid min-w-0 grid-cols-1 gap-4 @lg:grid-cols-2">
        {entries.map((entry) => (
          <ArchTile key={entry.filename} entry={entry} />
        ))}
      </div>
    </div>
  )
}
