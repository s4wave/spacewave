import { useMemo } from 'react'

import { LegalPageLayout } from '@s4wave/app/landing/LegalPageLayout.js'
import { detectPlatform } from '@s4wave/web/platform/detect-platform.js'

import { CliSection } from './CliSection.js'
import { downloadSubtitle } from './download-copy.js'
import {
  DOWNLOAD_MANIFEST,
  resolvePrimaryEntry,
  type DownloadOS,
} from './manifest.js'
import { PlatformSection } from './PlatformSection.js'
import { PrimaryDownloadButton } from './PrimaryDownloadButton.js'
import { WindowsBypassNotice } from './WindowsBypassNotice.js'

const PLATFORM_ORDER: readonly DownloadOS[] = ['macos', 'windows', 'linux']

// DownloadPage renders the desktop and CLI download landing page. The
// installer and CLI sections share the platform manifest but render
// separately so /download/cli can render the CLI-focused view.
export function DownloadPage({ cliOnly = false }: { cliOnly?: boolean }) {
  const detected = useMemo(() => {
    if (typeof navigator === 'undefined') return null
    return detectPlatform(navigator)
  }, [])

  const installerPrimary = useMemo(
    () => resolvePrimaryEntry(detected, DOWNLOAD_MANIFEST, 'installer'),
    [detected],
  )
  const cliPrimary = useMemo(
    () => resolvePrimaryEntry(detected, DOWNLOAD_MANIFEST, 'cli'),
    [detected],
  )

  const installerGroups = useMemo(
    () =>
      PLATFORM_ORDER.map((os) => ({
        os,
        entries: DOWNLOAD_MANIFEST.filter(
          (e) => e.kind === 'installer' && e.os === os,
        ),
      })),
    [],
  )
  const cliGroups = useMemo(
    () =>
      PLATFORM_ORDER.map((os) => ({
        os,
        entries: DOWNLOAD_MANIFEST.filter(
          (e) => e.kind === 'cli' && e.os === os,
        ),
      })),
    [],
  )

  return (
    <LegalPageLayout
      title={cliOnly ? 'Download Spacewave CLI' : 'Download Spacewave'}
      subtitle={downloadSubtitle(cliOnly)}
    >
      <section className="relative z-10 mx-auto flex w-full max-w-4xl min-w-0 flex-col items-center gap-16 px-4 pb-20 @lg:px-8 @lg:pb-24">
        {!cliOnly && (
          <section className="flex w-full flex-col items-center gap-12">
            <PrimaryDownloadButton entry={installerPrimary} />

            <div className="flex w-full flex-col gap-10">
              {installerGroups.map(({ os, entries }) => (
                <div key={os} className="flex min-w-0 flex-col gap-4">
                  <PlatformSection os={os} entries={entries} />
                  {os === 'windows' && <WindowsBypassNotice />}
                </div>
              ))}
            </div>
          </section>
        )}

        {!cliOnly && <div className="bg-foreground/7 h-px w-full" />}
        <CliSection primary={cliPrimary} groups={cliGroups} />
      </section>
    </LegalPageLayout>
  )
}
