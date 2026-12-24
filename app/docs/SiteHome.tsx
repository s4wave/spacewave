import { useCallback, useMemo } from 'react'
import { LuArrowRight, LuArrowLeft } from 'react-icons/lu'
import { useNavigate } from '@s4wave/web/router/router-context.js'
import { siteDefs } from './sections.js'
import type { DocSection } from './types.js'

const siteHomePaths: Record<
  string,
  { title: string; url: string; summary: string }[]
> = {
  users: [
    {
      title: 'Create your first Space',
      url: '/docs/users/start/create-your-first-space',
      summary: 'Pick a Quickstart and check that your work is really saved.',
    },
    {
      title: 'Drive and files',
      url: '/docs/users/files/drive-and-files',
      summary:
        'Folders, uploads, downloads, and the same files from a terminal.',
    },
    {
      title: 'Backup and lock setup',
      url: '/docs/users/accounts/backup-and-lock-setup',
      summary: 'Keep a way back into your account before it holds real work.',
    },
  ],
  'self-hosters': [
    {
      title: 'Choose how to run Spacewave',
      url: '/docs/self-hosters/start/choose-how-to-run-spacewave',
      summary: 'Browser, desktop, background service, or Cloud.',
    },
    {
      title: 'Storage modes',
      url: '/docs/self-hosters/storage/storage-modes',
      summary: 'Find out what actually holds each Space, and back that up.',
    },
    {
      title: 'Run the background service',
      url: '/docs/self-hosters/operations/upgrades-and-daemons',
      summary:
        'Run the service, point it at a directory, hand it over cleanly.',
    },
  ],
  developers: [
    {
      title: 'Developer start here',
      url: '/docs/developers/start/developer-start-here',
      summary: 'Pick a path: a live app, a plugin, or a change to Spacewave.',
    },
    {
      title: 'Build a live application',
      url: '/docs/developers/sync/build-a-live-application',
      summary: 'Share a typed schema and subscribe to live data from React.',
    },
    {
      title: 'Build a plugin',
      url: '/docs/developers/plugins/build-a-plugin',
      summary: 'Add an ObjectType and viewer that run inside a Space.',
    },
  ],
}

// sectionPreviewPages is how many page titles a section card shows.
const sectionPreviewPages = 3

// SiteHomeProps defines the props for SiteHome.
interface SiteHomeProps {
  siteId: string
  sections: DocSection[]
}

// SiteHome renders the per-site documentation landing with section cards.
export function SiteHome({ siteId, sections }: SiteHomeProps) {
  const navigate = useNavigate()
  const site = useMemo(() => siteDefs.find((s) => s.id === siteId), [siteId])

  const goToPage = useCallback(
    (url: string) => {
      navigate({ path: url })
    },
    [navigate],
  )

  const goToHub = useCallback(() => {
    navigate({ path: '/docs' })
  }, [navigate])

  // Other sites for cross-links.
  const otherSites = useMemo(
    () => siteDefs.filter((s) => s.id !== siteId),
    [siteId],
  )
  const startPaths = siteHomePaths[siteId] ?? []

  return (
    <div>
      <header className="mb-10">
        <button
          type="button"
          onClick={goToHub}
          className="text-foreground-alt/60 hover:text-foreground-alt mb-4 flex cursor-pointer items-center gap-1.5 text-xs transition-colors"
        >
          <LuArrowLeft className="size-3" />
          All Documentation
        </button>
        <h1 className="text-foreground mb-3 text-2xl font-semibold tracking-tight @lg:text-3xl">
          {site?.label ?? siteId}
        </h1>
        <p className="text-foreground-alt text-sm leading-relaxed text-pretty @lg:text-base">
          {site?.description}
        </p>
      </header>

      {startPaths.length > 0 && (
        <section className="mb-12">
          <h2 className="text-foreground mb-4 text-lg leading-snug font-semibold">
            Start here
          </h2>
          <div className="grid gap-4 @lg:grid-cols-3">
            {startPaths.map((path) => (
              <button
                type="button"
                key={path.url}
                onClick={() => goToPage(path.url)}
                className="border-foreground/8 bg-background-card/50 hover:border-foreground/15 group flex cursor-pointer flex-col items-start gap-2 rounded-lg border p-5 text-left transition-colors duration-200"
              >
                <h3 className="text-foreground text-base leading-snug font-semibold">
                  {path.title}
                </h3>
                <p className="text-foreground-alt/70 text-sm leading-relaxed">
                  {path.summary}
                </p>
                <span className="text-brand group-hover:text-brand-highlight mt-auto flex items-center gap-1.5 pt-2 text-xs font-medium transition-colors">
                  Open
                  <LuArrowRight className="size-3 transition-transform duration-200 group-hover:translate-x-0.5" />
                </span>
              </button>
            ))}
          </div>
        </section>
      )}

      {startPaths.length > 0 && (
        <h2 className="text-foreground mb-4 text-lg leading-snug font-semibold">
          All sections
        </h2>
      )}
      <div className="grid gap-4 @lg:grid-cols-2 @5xl:grid-cols-3">
        {sections.map((section) => {
          const firstPage = section.pages[0]
          return (
            <button
              type="button"
              key={section.id}
              onClick={() => firstPage && goToPage(firstPage.url)}
              disabled={!firstPage}
              className="border-foreground/6 bg-background-card/30 hover:border-foreground/12 group flex cursor-pointer flex-col items-start gap-3 rounded-lg border p-5 text-left transition-colors duration-200 disabled:cursor-default disabled:opacity-50"
            >
              <h3 className="text-foreground text-base leading-snug font-semibold">
                {section.label}
              </h3>
              <ul className="text-foreground-alt/70 flex flex-col gap-1.5 text-sm">
                {section.pages.slice(0, sectionPreviewPages).map((page) => (
                  <li key={page.url}>{page.title}</li>
                ))}
              </ul>
              <span className="text-brand group-hover:text-brand-highlight mt-auto flex items-center gap-1.5 pt-1 text-xs font-medium transition-colors">
                {section.pages.length}{' '}
                {section.pages.length === 1 ? 'page' : 'pages'}
                {firstPage && (
                  <LuArrowRight className="size-3 transition-transform duration-200 group-hover:translate-x-0.5" />
                )}
              </span>
            </button>
          )
        })}
      </div>

      {sections.every((s) => s.pages.length === 0) && (
        <div className="border-foreground/6 rounded-xl border border-dashed px-8 py-20 text-center">
          <p className="text-foreground-alt text-sm">
            No pages yet. Check back soon.
          </p>
        </div>
      )}

      {otherSites.length > 0 && (
        <div className="mt-10 border-t border-white/10 pt-6">
          <h3 className="text-foreground-alt/60 mb-3 text-xs font-semibold tracking-widest uppercase">
            Other Documentation
          </h3>
          <div className="flex flex-wrap gap-3">
            {otherSites.map((other) => (
              <button
                type="button"
                key={other.id}
                onClick={() => goToPage(`/docs/${other.id}`)}
                className="text-foreground-alt/70 hover:text-foreground cursor-pointer text-sm transition-colors"
              >
                {other.label}
              </button>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}
