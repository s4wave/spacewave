import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { LuChevronDown, LuLayers, LuLink, LuLogIn } from 'react-icons/lu'
import { isDesktop } from '@aptre/bldr'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'

import AnimatedLogo from '@s4wave/app/landing/AnimatedLogo.js'
import { useNavLinks } from '@s4wave/app/nav-links.js'
import { QuickstartCommands } from '@s4wave/app/quickstart/QuickstartCommands.js'
import {
  getQuickstartPath,
  type QuickstartOption,
} from '@s4wave/app/quickstart/options.js'
import { useVisibleQuickstartOptions } from '@s4wave/app/quickstart/useQuickstartOptions.js'
import { NewSpaceStorageChoice } from '@s4wave/app/session/dashboard/NewSpaceStorageChoice.js'
import type { Account } from '@s4wave/sdk/account/account.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { useBottomBarSetOpenMenu } from '@s4wave/web/frame/bottom-bar-context.js'
import { useNavigate } from '@s4wave/web/router/router-context.js'
import {
  getObjectTypeIconComponent,
  type ObjectTypeMetadataById,
} from '@s4wave/web/space/object-tree.js'
import {
  useStateAtom,
  useStateNamespace,
} from '@s4wave/web/state/persist-store.js'
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandList,
  CommandSeparator,
} from '@s4wave/web/ui/command.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'

import { DashboardGroupHeading, DashboardItem } from './DashboardItem.js'
import { CreateOrgSection, SecureAccountSection } from './HomeSetup.js'

export interface DashboardSpace {
  id: string
  name: string
  orgId?: string
  source?: string
  objectType?: string
}

export interface DashboardOrg {
  id: string
  displayName: string
}

export interface SessionDashboardProps {
  spaces: DashboardSpace[] | undefined
  orgs?: DashboardOrg[]
  onSpaceClick?: (space: DashboardSpace) => void
  // onQuickstartClick starts a quickstart. storage is a storage backend id,
  // or 'account' for the account's own storage. undefined uses the default
  // storage backend.
  onQuickstartClick?: (quickstartId: string, storage?: string) => void
  readOnly?: boolean
  isCloud?: boolean
  accountResource?: Resource<Account | null>
  session?: Session
  topStatus?: string
  objectTypeMetadataById?: ObjectTypeMetadataById
}

// SessionDashboard is a session's home page: the ways in, its Spaces, and what
// it can create. While the session has no Spaces it leads with the first thing
// to create and offers to secure the account; a cloud account also gets a
// welcome and can create an organization.
export function SessionDashboard({
  spaces,
  orgs,
  onSpaceClick,
  onQuickstartClick,
  readOnly,
  isCloud,
  accountResource,
  session,
  topStatus,
  objectTypeMetadataById,
}: SessionDashboardProps) {
  const isLoading = spaces === undefined
  const isEmpty = spaces?.length === 0
  const quickstartOptions = useVisibleQuickstartOptions()
  const [storage, setStorage] = useState('')

  const handleQuickstartClick = useCallback(
    (quickstartId: string) => {
      onQuickstartClick?.(quickstartId, storage || undefined)
    },
    [onQuickstartClick, storage],
  )
  const handleQuickstartCommand = useCallback(
    (opt: QuickstartOption) => {
      handleQuickstartClick(opt.id)
    },
    [handleQuickstartClick],
  )

  return (
    <div className="bg-background-landing relative flex h-full w-full flex-col overflow-hidden">
      <QuickstartCommands onQuickstart={handleQuickstartCommand} />
      <div className="relative z-10 p-3">
        <DashboardNav />
      </div>

      {topStatus && (
        <div className="pointer-events-none absolute inset-x-0 top-14 z-20 flex justify-center px-4">
          <div className="border-border/60 bg-background/80 rounded-full border px-3 py-1 shadow-sm backdrop-blur">
            <LoadingInline label={topStatus} tone="muted" size="sm" />
          </div>
        </div>
      )}

      <div className="very-short:justify-start very-short:py-2 relative z-10 flex min-h-0 flex-1 flex-col items-center justify-center-safe overflow-y-auto px-4 py-8">
        {isEmpty && isCloud && !readOnly && (
          <div className="mb-6 text-center">
            <h1 className="text-foreground text-2xl font-semibold tracking-tight">
              Welcome to Spacewave
            </h1>
            <p className="text-foreground-alt mt-1 text-sm">
              Your subscription is active.
            </p>
          </div>
        )}
        {!isEmpty && (
          <AnimatedLogo
            followMouse={true}
            containerClassName="mb-8 very-short:hidden"
          />
        )}

        <div className="very-short:shrink-0 very-short:sm:max-w-2xl w-full max-w-md">
          <DashboardCommandPalette
            spaces={spaces}
            orgs={orgs}
            onSpaceClick={onSpaceClick}
            onQuickstartClick={handleQuickstartClick}
            quickstartOptions={quickstartOptions}
            objectTypeMetadataById={objectTypeMetadataById}
            isLoading={isLoading}
            isEmpty={isEmpty}
            canCreate={!readOnly}
          />
          {!readOnly && (
            <NewSpaceStorageChoice value={storage} onChange={setStorage} />
          )}
        </div>

        {isEmpty && !readOnly && (
          <div className="mt-6 w-full max-w-md shrink-0 space-y-6">
            <SecureAccountSection
              accountResource={accountResource}
              session={session}
            />
            {isCloud && <CreateOrgSection />}
          </div>
        )}
      </div>
    </div>
  )
}

function DashboardNav() {
  const nav = useNavLinks()
  const links = [
    ...(!isDesktop ? [{ text: 'Download', onClick: nav.download }] : []),
    { text: 'Docs', onClick: nav.docs },
    { text: 'Blog', onClick: nav.blog },
    { text: 'Release notes', onClick: nav.changelog },
    { text: 'Support', onClick: nav.support },
    { text: 'Legal', onClick: nav.legal },
  ]

  return (
    <nav
      aria-label="Spacewave"
      className="flex flex-wrap items-center gap-x-1 pointer-coarse:justify-center"
    >
      {links.map((link) => (
        <button
          key={link.text}
          type="button"
          onClick={link.onClick}
          className="text-foreground-alt/70 hover:text-foreground focus-visible:outline-brand h-7 cursor-pointer rounded px-2 text-xs font-medium whitespace-nowrap transition-colors focus-visible:outline-2 pointer-coarse:min-h-11 pointer-coarse:min-w-11"
        >
          {link.text}
        </button>
      ))}
    </nav>
  )
}

interface DashboardCommandPaletteProps {
  spaces: DashboardSpace[] | undefined
  orgs?: DashboardOrg[]
  objectTypeMetadataById?: ObjectTypeMetadataById
  onSpaceClick?: (space: DashboardSpace) => void
  onQuickstartClick?: (quickstartId: string) => void
  quickstartOptions: QuickstartOption[]
  isLoading: boolean
  isEmpty: boolean
  canCreate: boolean
}

// DashboardJoinGroup owns navigation to the two non-creation entry points.
function DashboardJoinGroup() {
  const navigate = useNavigate()
  const setOpenMenu = useBottomBarSetOpenMenu()
  const namespace = useStateNamespace(['session-settings'])
  const [, setDetailsPath] = useStateAtom<string>(
    namespace,
    'details-path',
    '/',
  )

  const handleLinkDevice = useCallback(() => {
    setDetailsPath('/link-device')
    setOpenMenu?.('account')
  }, [setDetailsPath, setOpenMenu])

  return (
    <>
      <CommandGroup heading="Join" variant="compact">
        <DashboardItem
          value="join-space"
          icon={LuLogIn}
          label="Join Space"
          detail="With an invite code or link"
          onSelect={() => navigate({ path: './join' })}
        />
        <DashboardItem
          value="join-link-device"
          icon={LuLink}
          label="Link a device"
          detail="Use this account on another device"
          onSelect={handleLinkDevice}
        />
      </CommandGroup>
      <CommandSeparator variant="subtle" />
    </>
  )
}

// DashboardCreateGroup lists the things a person can make. leadId marks the one
// to start with when there is nothing yet.
function DashboardCreateGroup({
  options,
  leadId,
  onSelect,
}: {
  options: QuickstartOption[]
  leadId?: string
  onSelect: (option: QuickstartOption) => void
}) {
  if (options.length === 0) return null
  return (
    <CommandGroup heading="Create" variant="compact">
      {options.map((option) => (
        <DashboardItem
          key={option.id}
          value={`create-${option.id}`}
          icon={option.icon}
          iconTone={option.id === leadId ? 'brand' : 'muted'}
          label={option.name}
          detail={option.description}
          keywords={option.keywords}
          experimental={option.experimental}
          onSelect={() => onSelect(option)}
        />
      ))}
    </CommandGroup>
  )
}

interface DashboardSpaceGroupsProps {
  hasSpaces: boolean
  personalSpaces: DashboardSpace[]
  orgSections: Array<{ org: DashboardOrg; spaces: DashboardSpace[] }>
  createQuickstartOptions: QuickstartOption[]
  objectTypeMetadataById: ObjectTypeMetadataById | undefined
  onSpaceSelect: (space: DashboardSpace) => void
  onQuickstartSelect: (option: QuickstartOption) => void
}

// DashboardSpaceGroups renders personal, organization, and creation sections
// after the session contains at least one Space.
function DashboardSpaceGroups({
  hasSpaces,
  personalSpaces,
  orgSections,
  createQuickstartOptions,
  objectTypeMetadataById,
  onSpaceSelect,
  onQuickstartSelect,
}: DashboardSpaceGroupsProps) {
  const navigate = useNavigate()
  const hasOrgs = orgSections.length > 0

  return (
    <>
      {hasSpaces && personalSpaces.length > 0 && (
        <CommandGroup
          heading={
            <DashboardGroupHeading
              label={hasOrgs ? 'Personal' : 'Spaces'}
              count={personalSpaces.length}
            />
          }
          variant="compact"
        >
          {personalSpaces.map((space) => (
            <DashboardSpaceItem
              key={space.id}
              space={space}
              objectTypeMetadataById={objectTypeMetadataById}
              onSelect={onSpaceSelect}
            />
          ))}
        </CommandGroup>
      )}

      {orgSections.map(({ org, spaces }) => (
        <CommandGroup
          key={org.id}
          heading={
            <DashboardGroupHeading
              label={org.displayName}
              count={spaces.length}
              onOpen={() => navigate({ path: `./org/${org.id}` })}
            />
          }
          variant="compact"
        >
          {spaces.length === 0 ? (
            <p className="text-foreground-alt/70 px-2.5 py-2 text-xs">
              No Spaces yet
            </p>
          ) : (
            spaces.map((space) => (
              <DashboardSpaceItem
                key={space.id}
                space={space}
                objectTypeMetadataById={objectTypeMetadataById}
                orgName={org.displayName}
                onSelect={onSpaceSelect}
              />
            ))
          )}
        </CommandGroup>
      ))}

      <DashboardCreateGroup
        options={createQuickstartOptions}
        onSelect={onQuickstartSelect}
      />
    </>
  )
}

interface DashboardSpaceItemProps {
  space: DashboardSpace
  objectTypeMetadataById: ObjectTypeMetadataById | undefined
  orgName?: string
  onSelect: (space: DashboardSpace) => void
}

// DashboardSpaceItem applies object-type presentation to one selectable Space.
function DashboardSpaceItem({
  space,
  objectTypeMetadataById,
  orgName,
  onSelect,
}: DashboardSpaceItemProps) {
  return (
    <DashboardItem
      value={`space-${space.name}-${space.id}`}
      icon={
        space.objectType
          ? getObjectTypeIconComponent(
              space.objectType,
              objectTypeMetadataById,
              LuLayers,
            )
          : LuLayers
      }
      iconTone="brand"
      label={space.name}
      detail={getSpaceSourceLabel(space.source)}
      identifier={space.id}
      keywords={[
        space.id,
        space.source ?? '',
        space.objectType ?? '',
        orgName ?? '',
      ]}
      onSelect={() => onSelect(space)}
    />
  )
}

function DashboardCommandPalette({
  spaces,
  orgs,
  objectTypeMetadataById,
  onSpaceClick,
  onQuickstartClick,
  quickstartOptions,
  isLoading,
  isEmpty,
  canCreate,
}: DashboardCommandPaletteProps) {
  const inputRef = useRef<HTMLInputElement>(null)
  const navigate = useNavigate()

  const createQuickstartOptions = useMemo(
    () =>
      canCreate
        ? quickstartOptions.filter(
            (opt) => opt.id !== 'account' && opt.id !== 'pair',
          )
        : [],
    [canCreate, quickstartOptions],
  )

  // Lead an empty home with a Drive, the start most people want.
  const leadOption =
    createQuickstartOptions.find((opt) => opt.id === 'drive') ??
    createQuickstartOptions[0]
  const firstOptions = [
    ...createQuickstartOptions.filter((opt) => opt === leadOption),
    ...createQuickstartOptions.filter((opt) => opt !== leadOption),
  ]

  // Render every space so search can match all of them. The CommandList
  // scrolls past the fixed palette height instead of truncating the list.
  const recentSpaces = useMemo(() => spaces ?? [], [spaces])

  const hasSpaces = recentSpaces.length > 0
  const [query, setQuery] = useState('')
  const [listRef, cueRef, spacesHidden] = useHiddenSpaces()
  const showScrollCue = spacesHidden && query.length === 0

  const handleSpaceSelect = useCallback(
    (space: DashboardSpace) => {
      onSpaceClick?.(space)
    },
    [onSpaceClick],
  )

  const handleQuickstartSelect = useCallback(
    (opt: QuickstartOption) => {
      if (onQuickstartClick) {
        onQuickstartClick(opt.id)
        return
      }
      navigate({ path: getQuickstartPath(opt) })
    },
    [navigate, onQuickstartClick],
  )

  const { personalSpaces, orgSections } = useMemo(() => {
    const personal: DashboardSpace[] = []
    const orgMap = new Map<string, DashboardSpace[]>()
    for (const space of recentSpaces) {
      if (space.orgId) {
        const list = orgMap.get(space.orgId)
        if (list) {
          list.push(space)
        } else {
          orgMap.set(space.orgId, [space])
        }
      } else {
        personal.push(space)
      }
    }
    const sections: Array<{ org: DashboardOrg; spaces: DashboardSpace[] }> = []
    if (orgs) {
      for (const org of orgs) {
        sections.push({ org, spaces: orgMap.get(org.id) ?? [] })
      }
    }
    return { personalSpaces: personal, orgSections: sections }
  }, [recentSpaces, orgs])

  return (
    <Command
      label={hasSpaces ? 'Search Spaces' : 'Get started'}
      variant="dashboard"
    >
      <CommandInput
        ref={inputRef}
        variant="dashboard"
        placeholder={hasSpaces ? 'Search Spaces…' : 'Search…'}
        value={query}
        onValueChange={setQuery}
      />
      <CommandList
        ref={listRef}
        variant="transparent"
        className="very-short:sm:[&_[cmdk-list-sizer]]:grid very-short:sm:[&_[cmdk-list-sizer]]:grid-cols-2 very-short:sm:[&_[cmdk-list-sizer]]:items-start very-short:sm:[&_[cmdk-separator]]:hidden overscroll-y-contain"
      >
        <CommandEmpty variant="dashboard">
          {isLoading ? (
            <div className="flex items-center justify-center">
              <LoadingInline label="Loading Spaces" tone="muted" size="sm" />
            </div>
          ) : (
            'No results'
          )}
        </CommandEmpty>

        <DashboardJoinGroup />

        {isEmpty ? (
          <DashboardCreateGroup
            options={firstOptions}
            leadId={leadOption?.id}
            onSelect={handleQuickstartSelect}
          />
        ) : (
          <DashboardSpaceGroups
            hasSpaces={hasSpaces}
            personalSpaces={personalSpaces}
            orgSections={orgSections}
            createQuickstartOptions={createQuickstartOptions}
            objectTypeMetadataById={objectTypeMetadataById}
            onSpaceSelect={handleSpaceSelect}
            onQuickstartSelect={handleQuickstartSelect}
          />
        )}
      </CommandList>
      {showScrollCue && (
        <div
          ref={cueRef}
          role="note"
          className="border-foreground/8 bg-background-card/80 text-foreground-alt/70 flex h-7 shrink-0 items-center justify-center gap-1 border-t text-xs select-none"
        >
          <LuChevronDown className="size-3" />
          Scroll to see all {recentSpaces.length} Spaces
        </div>
      )}
    </Command>
  )
}

// useHiddenSpaces reports whether the last Space of the list starts out below
// the room the list has. The room includes the scroll cue's own height, so
// showing the cue cannot be the reason to keep it.
function useHiddenSpaces() {
  const [list, setList] = useState<HTMLElement | null>(null)
  const cueRef = useRef<HTMLDivElement>(null)
  const [hidden, setHidden] = useState(false)
  useEffect(() => {
    if (!list) return
    const measure = () => {
      const room = list.clientHeight + (cueRef.current?.offsetHeight ?? 0)
      const last = [
        ...list.querySelectorAll('[cmdk-item][data-value^="space-"]'),
      ].at(-1)
      const bottom = last
        ? last.getBoundingClientRect().bottom - list.getBoundingClientRect().top
        : 0
      setHidden(bottom > room + 1)
    }
    const observer = new ResizeObserver(measure)
    observer.observe(list)
    for (const child of list.children) observer.observe(child)
    list.addEventListener('scroll', measure, { passive: true })
    return () => {
      list.removeEventListener('scroll', measure)
      observer.disconnect()
    }
  }, [list])
  return [setList, cueRef, hidden] as const
}

// getSpaceSourceLabel says whose Space it is, or nothing when that is unknown.
function getSpaceSourceLabel(source: string | undefined): string | undefined {
  if (source === 'created') return 'Owned'
  if (source === 'shared') return 'Shared'
  return undefined
}
