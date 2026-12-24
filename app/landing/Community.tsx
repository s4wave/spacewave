/* eslint-disable react-doctor/no-giant-component */
import { useCallback, useMemo, useState } from 'react'
import {
  LuGithub,
  LuShield,
  LuWifi,
  LuHardDrive,
  LuPuzzle,
  LuGitFork,
  LuMessageSquare,
  LuBookOpen,
  LuArrowRight,
  LuSearch,
} from 'react-icons/lu'
import {
  DISCORD_INVITE_URL,
  GITHUB_ISSUES_URL,
  GITHUB_REPO_URL,
} from '@s4wave/app/github.js'
import { useStaticHref } from '@s4wave/app/prerender/static-context.js'
import { useInvokeCommand } from '@s4wave/web/command/index.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { ExternalLink } from './ExternalLink.js'
import {
  licenseEntries,
  groupByCategory,
  type AnnotatedLicenseEntry,
} from '@s4wave/app/licenses/data.js'
import { LegalPageLayout } from './LegalPageLayout.js'
import { PageSectionHeading } from './PageSection.js'

const PRINCIPLES = [
  {
    icon: LuShield,
    title: 'End-to-end encrypted',
    body: 'All data is end-to-end encrypted by default. Protect your account with a password, a long PIN, or a passkey that can derive keys, and only your devices can unlock it.',
  },
  {
    icon: LuWifi,
    title: 'Local-first, always',
    body: 'Your devices talk directly. Cloud relay and backup are optional and always encrypted.',
  },
  {
    icon: LuHardDrive,
    title: 'Your data, wherever you want it',
    body: "Most apps store your data in someone else's database. Spacewave runs on your device and stores data wherever you want.",
  },
  {
    icon: LuPuzzle,
    title: 'Fully extensible',
    body: 'Add plugins, modify the source, or build something entirely new. Share your creations with others through Spacewave itself.',
  },
]

const CONTRIBUTE_PATHS = [
  {
    icon: LuGitFork,
    title: 'Code',
    description: 'Fix a bug, build a feature, improve the architecture.',
    href: GITHUB_ISSUES_URL,
    linkText: 'Browse open issues',
  },
  {
    icon: LuBookOpen,
    title: 'Documentation',
    description: 'Write guides, improve docs, translate for new audiences.',
    href: `${GITHUB_REPO_URL}/blob/master/CONTRIBUTING.md`,
    linkText: 'Help with docs',
  },
  {
    icon: LuMessageSquare,
    title: 'Community',
    description: 'Connect with other Spacewave users and contributors.',
    href: DISCORD_INVITE_URL,
    linkText: 'Join our Discord',
  },
]

const devCount = licenseEntries.filter((e) => e.isDev).length

function describeSource(entry: AnnotatedLicenseEntry): string {
  if (entry.source === 'both') return 'Go + JS'
  if (entry.source === 'go') return 'Go'
  return 'JS'
}

function formatDependencyDetails(entry: AnnotatedLicenseEntry): string {
  const lines = [
    `Name: ${entry.name}`,
    `Version: ${entry.version}`,
    `License: ${entry.spdx}`,
    `Source: ${describeSource(entry)}`,
    `Category: ${entry.category}`,
  ]
  if (entry.purpose) lines.push(`Purpose: ${entry.purpose}`)
  if (entry.repo) lines.push(`URL: ${entry.repo}`)
  return lines.join('\n')
}

export function Community() {
  const invokeCommand = useInvokeCommand()
  const licensesHref = useStaticHref('/licenses')
  const [showDev, setShowDev] = useState(false)
  const [search, setSearch] = useState('')
  const filtered = useMemo(() => {
    let entries = showDev
      ? licenseEntries
      : licenseEntries.filter((e) => !e.isDev)
    if (search) {
      const q = search.toLowerCase()
      entries = entries.filter(
        (e) =>
          e.name.toLowerCase().includes(q) ||
          e.purpose?.toLowerCase().includes(q),
      )
    }
    return entries
  }, [showDev, search])
  const ossGroups = useMemo(() => groupByCategory(filtered), [filtered])
  const ossStats = useMemo(() => {
    const goCount = filtered.filter(
      (e) => e.source === 'go' || e.source === 'both',
    ).length
    const jsCount = filtered.filter(
      (e) => e.source === 'js' || e.source === 'both',
    ).length
    const spdxSet = new Set(filtered.map((e) => e.spdx))
    return {
      total: filtered.length,
      goCount,
      jsCount,
      uniqueLicenses: spdxSet.size,
    }
  }, [filtered])
  const handleCopyDependency = useCallback((entry: AnnotatedLicenseEntry) => {
    navigator.clipboard.writeText(formatDependencyDetails(entry)).then(
      () => {
        toast.success('Copied dependency details', {
          description: entry.name,
          duration: 2000,
        })
      },
      () => {
        toast.error('Copy failed', {
          description: `Could not copy ${entry.name}.`,
        })
      },
    )
  }, [])
  const handleEmailSupport = useCallback(() => {
    invokeCommand('spacewave.help.email-support')
  }, [invokeCommand])

  return (
    <LegalPageLayout
      title="Built in the open, for everyone"
      subtitle="Spacewave is free and open-source software built by the community."
      actions={
        <div className="mx-auto flex max-w-xs flex-col justify-center gap-3 @md:max-w-none @md:flex-row">
          <ExternalLink
            href={GITHUB_REPO_URL}
            className="border-brand/40 bg-brand/10 hover:border-brand/60 hover:bg-brand/15 text-foreground flex items-center justify-center gap-2.5 rounded-lg border px-6 py-3 text-sm font-medium transition hover:no-underline"
          >
            <LuGithub className="size-5" />
            View on GitHub
          </ExternalLink>
          <button
            type="button"
            onClick={handleEmailSupport}
            className="border-foreground/15 bg-background/50 hover:border-brand/40 hover:bg-brand/8 text-foreground flex items-center justify-center gap-2.5 rounded-lg border px-6 py-3 text-sm font-medium transition"
          >
            <LuMessageSquare className="size-5" />
            Email Support
          </button>
        </div>
      }
    >
      {/* Contribute */}
      <section className="mx-auto w-full max-w-4xl px-4 pt-4 pb-10 @lg:px-8 @lg:pb-12">
        <PageSectionHeading>Get involved</PageSectionHeading>
        <div className="grid gap-4 @lg:grid-cols-3">
          {CONTRIBUTE_PATHS.map((c) => (
            <ExternalLink
              key={c.title}
              href={c.href}
              className="border-foreground/8 hover:border-foreground/15 bg-background-card/50 group flex flex-col gap-3 rounded-lg border p-5 font-normal transition hover:-translate-y-0.5 hover:no-underline"
            >
              <c.icon className="text-foreground-alt group-hover:text-brand size-5 transition-colors" />
              <h3 className="text-foreground text-base font-semibold">
                {c.title}
              </h3>
              <p className="text-foreground-alt text-sm leading-relaxed">
                {c.description}
              </p>
              <span className="text-brand mt-auto flex items-center gap-1 pt-2 text-sm font-medium">
                {c.linkText}
                <LuArrowRight className="size-3.5 transition-transform group-hover:translate-x-1" />
              </span>
            </ExternalLink>
          ))}
        </div>
      </section>

      {/* Principles */}
      <section className="mx-auto w-full max-w-4xl px-4 py-10 @lg:px-8 @lg:py-12">
        <PageSectionHeading>What we believe</PageSectionHeading>
        <div className="grid gap-x-8 gap-y-10 @lg:grid-cols-2">
          {PRINCIPLES.map((p) => (
            <div key={p.title} className="flex items-start gap-4">
              <div className="bg-brand/8 flex size-10 shrink-0 items-center justify-center rounded-lg">
                <p.icon className="text-brand size-5" />
              </div>
              <div className="min-w-0">
                <h3 className="text-foreground mb-1.5 text-base leading-snug font-semibold">
                  {p.title}
                </h3>
                <p className="text-foreground-alt text-sm leading-relaxed">
                  {p.body}
                </p>
              </div>
            </div>
          ))}
        </div>
      </section>

      {/* Built With Open Source */}
      <section className="mx-auto w-full max-w-4xl px-4 py-10 @lg:px-8 @lg:py-12">
        <PageSectionHeading
          lead={
            <>
              {ossStats.total} packages &middot; {ossStats.goCount} Go &middot;{' '}
              {ossStats.jsCount} JS &middot; {ossStats.uniqueLicenses} license
              types
            </>
          }
        >
          Built with open source
        </PageSectionHeading>
        <div className="mb-8 flex flex-col gap-3 @md:flex-row @md:items-center @md:justify-between">
          <div className="relative w-full @md:max-w-sm">
            <LuSearch className="text-foreground-alt/60 pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2" />
            <input
              aria-label="Filter packages"
              type="text"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="Filter packages…"
              className="border-foreground/10 bg-background-card/50 text-foreground placeholder:text-foreground-alt/60 focus:border-brand/50 h-10 w-full rounded-lg border pr-3 pl-9 text-sm transition-colors outline-none"
            />
          </div>
          {devCount > 0 && (
            <label className="text-foreground-alt hover:text-foreground flex min-h-10 cursor-pointer items-center gap-2 text-sm transition-colors">
              <input
                type="checkbox"
                checked={showDev}
                onChange={(e) => setShowDev(e.target.checked)}
                className="accent-brand size-4"
              />
              Show {devCount} dev{' '}
              {devCount === 1 ? 'dependency' : 'dependencies'}
            </label>
          )}
        </div>
        {ossGroups.length === 0 ? (
          <div className="text-foreground-alt/60 py-8 text-center text-sm">
            No packages match &ldquo;{search}&rdquo;
          </div>
        ) : (
          <div className="space-y-10">
            {ossGroups.map(({ category, entries }) => (
              <div key={category.id}>
                <div className="mb-3 flex items-baseline gap-2">
                  <h3 className="text-foreground text-base font-semibold select-none">
                    {category.id === 'internal' ? 'Our Stack' : category.label}
                  </h3>
                  <span className="text-foreground-alt/60 text-sm tabular-nums">
                    {entries.length}
                  </span>
                </div>
                <div className="grid gap-3 @xl:grid-cols-2">
                  {entries.map((entry) => (
                    <div
                      key={`${entry.name}:${entry.version}:${entry.spdx}:${entry.source}:${entry.repo ?? 'local'}`}
                      onClick={() => handleCopyDependency(entry)}
                      onKeyDown={(e) => {
                        if (e.key !== 'Enter' && e.key !== ' ') return
                        e.preventDefault()
                        handleCopyDependency(entry)
                      }}
                      role="button"
                      tabIndex={0}
                      aria-label={`Copy dependency details for ${entry.name}`}
                      className="border-foreground/6 bg-background-card/30 hover:border-foreground/12 hover:bg-background-card/50 flex min-w-0 cursor-pointer flex-col gap-1 rounded-lg border p-4 transition-colors"
                    >
                      <div className="text-foreground truncate text-sm font-medium">
                        {entry.repo ? (
                          <ExternalLink
                            href={entry.repo}
                            onClick={(e) => e.stopPropagation()}
                            className="text-foreground hover:text-brand"
                          >
                            {entry.name}
                          </ExternalLink>
                        ) : (
                          entry.name
                        )}
                      </div>
                      {entry.purpose && (
                        <p className="text-foreground-alt text-xs leading-relaxed">
                          {entry.purpose}
                        </p>
                      )}
                      <div className="text-foreground-alt/60 mt-auto flex gap-1.5 pt-1 text-xs">
                        <span className="shrink-0">
                          {describeSource(entry)}
                        </span>
                        <span aria-hidden>&middot;</span>
                        <span className="shrink-0">{entry.spdx}</span>
                        <span aria-hidden>&middot;</span>
                        <span
                          title={entry.version}
                          className="min-w-0 truncate"
                        >
                          {entry.version}
                        </span>
                      </div>
                    </div>
                  ))}
                </div>
              </div>
            ))}
          </div>
        )}
        <p className="text-foreground-alt/60 mt-8 text-center text-xs">
          Full license texts available at{' '}
          <a
            href={licensesHref}
            className="text-brand/70 hover:text-brand underline transition-colors"
          >
            /licenses
          </a>
        </p>
      </section>

      {/* Open source acknowledgment */}
      <section className="mx-auto w-full max-w-3xl px-4 pt-6 pb-20 text-center @lg:px-8 @lg:pb-24">
        <p className="text-foreground-alt mb-4 text-sm leading-relaxed text-balance">
          Spacewave is built with Go, TypeScript, React, WebAssembly, and
          WebRTC, running in web browsers, Linux, and other operating systems.
          We are grateful to everyone behind these projects.
        </p>
        <ExternalLink
          href={GITHUB_REPO_URL}
          className="text-brand hover:text-brand-highlight mt-4 inline-flex items-center gap-2 text-sm underline"
        >
          <LuGithub className="size-4" />
          Contribute to Spacewave
        </ExternalLink>
      </section>
    </LegalPageLayout>
  )
}
