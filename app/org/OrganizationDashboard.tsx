import { useCallback, useMemo } from 'react'
import {
  LuArrowRight,
  LuBuilding2,
  LuLayers,
  LuLogIn,
  LuPlus,
} from 'react-icons/lu'

import { useBottomBarSetOpenMenu } from '@s4wave/web/frame/bottom-bar-context.js'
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
} from '@s4wave/web/ui/command.js'
import {
  DashboardGroupHeading,
  DashboardItem,
} from '@s4wave/app/session/dashboard/DashboardItem.js'
import { useVisibleQuickstartOptions } from '@s4wave/app/quickstart/useQuickstartOptions.js'
import { useSessionNavigate } from '@s4wave/web/contexts/resource-contexts.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'

import { MissingBillingAccountBanner } from './MissingBillingAccountBanner.js'
import { useOrgContainerState } from './org-container-context.js'
import {
  ORG_DETAILS_LENS_KEY,
  ORG_DETAILS_NAMESPACE,
  type OrgDetailsLens,
} from './org-constants.js'

// OrganizationDashboard renders the main content area for an organization.
// OrganizationDashboard mirrors SessionDashboard: a command palette with a
// space list and actions.
export function OrganizationDashboard() {
  const {
    orgId,
    orgName,
    orgState,
    degraded,
    isOwner,
    spaces,
    billingAccountId,
  } = useOrgContainerState()
  const navigateSession = useSessionNavigate()
  const setOpenMenu = useBottomBarSetOpenMenu()
  const detailsNs = useStateNamespace(ORG_DETAILS_NAMESPACE)
  const [, setDetailsLens] = useStateAtom<OrgDetailsLens>(
    detailsNs,
    ORG_DETAILS_LENS_KEY,
    'members',
  )
  const isEmpty = spaces.length === 0

  const handleSpaceClick = useCallback(
    (spaceId: string) => {
      navigateSession({ path: `org/${orgId}/so/${spaceId}` })
    },
    [navigateSession, orgId],
  )

  const handleCreateSpace = useCallback(
    (quickstartId: string) => {
      navigateSession({ path: `org/${orgId}/new/${quickstartId}` })
    },
    [navigateSession, orgId],
  )

  const handleJoinSpace = useCallback(() => {
    navigateSession({ path: 'join' })
  }, [navigateSession])
  const handleIssueClick = useCallback(() => {
    setDetailsLens('recovery')
    setOpenMenu?.('organization')
  }, [setOpenMenu, setDetailsLens])
  const handleConfigureBilling = useCallback(() => {
    navigateSession({ path: 'billing' })
  }, [navigateSession])

  const showMissingBillingBanner = !!orgState && !billingAccountId
  const visibleQuickstartOptions = useVisibleQuickstartOptions()

  // Filter quickstart options to space-creating ones (no account/pair/local).
  const quickstartOptions = useMemo(
    () =>
      visibleQuickstartOptions.filter(
        (opt) =>
          opt.id !== 'account' && opt.id !== 'pair' && opt.id !== 'local',
      ),
    [visibleQuickstartOptions],
  )

  return (
    <div className="bg-background-landing relative flex h-full w-full flex-col overflow-hidden">
      {(degraded || showMissingBillingBanner) && (
        <div className="relative z-10">
          {degraded && (
            <ViewerNotice
              testId="org-degraded"
              role="alert"
              tone="alert"
              actions={
                <DashboardButton
                  icon={<LuArrowRight aria-hidden className="size-3.5" />}
                  onClick={handleIssueClick}
                >
                  Open recovery
                </DashboardButton>
              }
            >
              This organization&apos;s data didn&apos;t load. Its spaces still
              open below while you repair it.
            </ViewerNotice>
          )}
          {showMissingBillingBanner && (
            <MissingBillingAccountBanner
              isOwner={isOwner}
              onConfigureBilling={handleConfigureBilling}
            />
          )}
        </div>
      )}

      <div className="relative z-10 flex flex-1 flex-col items-center justify-center overflow-y-auto px-4 py-8">
        <div className="mb-6 flex w-full max-w-md min-w-0 items-center justify-center gap-2.5">
          <span
            aria-hidden
            className="bg-brand/10 text-brand flex size-9 shrink-0 items-center justify-center rounded-lg"
          >
            <LuBuilding2 className="size-5" />
          </span>
          <h1 className="text-foreground min-w-0 text-lg leading-snug font-semibold tracking-tight break-words">
            {orgName}
          </h1>
        </div>

        <div className="w-full max-w-md">
          <Command
            label={!isEmpty ? 'Search Spaces' : 'Get started'}
            variant="dashboard"
          >
            <CommandInput
              variant="dashboard"
              placeholder={!isEmpty ? 'Search Spaces…' : 'Search…'}
            />
            <CommandList variant="transparent" className="overscroll-y-contain">
              <CommandEmpty variant="dashboard">No results</CommandEmpty>

              {!isEmpty && (
                <CommandGroup
                  heading={
                    <DashboardGroupHeading
                      label="Spaces"
                      count={spaces.length}
                      action={
                        <button
                          type="button"
                          onClick={(e) => {
                            e.stopPropagation()
                            handleCreateSpace('drive')
                          }}
                          className="text-brand hover:text-brand-highlight focus-visible:outline-brand -my-1 flex min-h-6 cursor-pointer items-center gap-1 rounded text-xs font-medium transition-colors focus-visible:outline-2"
                        >
                          <LuPlus aria-hidden className="size-3.5" />
                          New Drive
                        </button>
                      }
                    />
                  }
                  variant="compact"
                >
                  {spaces.map((space) => (
                    <DashboardItem
                      key={space.id}
                      value={`space-${space.displayName}-${space.id}`}
                      icon={LuLayers}
                      iconTone="brand"
                      label={space.displayName || space.id || 'Space'}
                      onSelect={() => handleSpaceClick(space.id ?? '')}
                    />
                  ))}
                </CommandGroup>
              )}

              <CommandGroup heading="Create" variant="compact">
                {quickstartOptions.map((opt) => (
                  <DashboardItem
                    key={opt.id}
                    value={`create-${opt.id}`}
                    icon={opt.icon}
                    label={opt.name}
                    detail={opt.description}
                    keywords={opt.keywords}
                    experimental={opt.experimental}
                    onSelect={() => handleCreateSpace(opt.id)}
                  />
                ))}
              </CommandGroup>
              <CommandGroup heading="Join" variant="compact">
                <DashboardItem
                  value="join-space"
                  icon={LuLogIn}
                  label="Join Space"
                  detail="With an invite code or link"
                  onSelect={handleJoinSpace}
                />
              </CommandGroup>
            </CommandList>
          </Command>
        </div>
      </div>
    </div>
  )
}
