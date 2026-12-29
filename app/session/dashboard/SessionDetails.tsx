import {
  lazy,
  useCallback,
  useEffect,
  useMemo,
  useState,
  type ReactNode,
} from 'react'
import { LuCode, LuHardDrive, LuShield, LuUserCog } from 'react-icons/lu'
import { useWatchStateRpc } from '@aptre/bldr-react'
import { RxPerson } from 'react-icons/rx'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'

import { BillingSection } from '@s4wave/app/billing/BillingSection.js'
import { useSessionList } from '@s4wave/app/hooks/useSessionList.js'
import { useSessionMetadata } from '@s4wave/app/hooks/useSessionMetadata.js'
import { SessionLockMode } from '@s4wave/core/session/session.pb.js'
import type { Account } from '@s4wave/sdk/account/account.js'
import type { Root } from '@s4wave/sdk/root/root.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import {
  RootContext,
  SessionContext,
  useSessionIndex,
  useSessionNavigate,
} from '@s4wave/web/contexts/resource-contexts.js'
import { useContainerDensity } from '@s4wave/web/hooks/useContainerDensity.js'
import { useMountAccount } from '@s4wave/web/hooks/useMountAccount.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'
import { Route, Router, Routes, type To } from '@s4wave/web/router/router.js'
import { resolvePath, useNavigate } from '@s4wave/web/router/router-context.js'
import {
  useStateAtom,
  useStateNamespace,
} from '@s4wave/web/state/persist-store.js'
import { cn } from '@s4wave/web/style/utils.js'
import {
  InspectorLensTabs,
  type InspectorLens,
} from '@s4wave/web/frame/InspectorLensTabs.js'
import { toast } from '@s4wave/web/ui/toast.js'
import {
  WatchDisplayNameRequest,
  WatchDisplayNameResponse,
} from '@s4wave/sdk/session/session.pb.js'

import { AccountDashboardStateProvider } from './AccountDashboardStateContext.js'
import { AuthMethodsSection } from './AuthMethodsSection.js'
import { CryptoKeysSection } from './CryptoKeysSection.js'
import { DeveloperSection } from './DeveloperSection.js'
import { CodeEditorSection } from './CodeEditorSection.js'
import { DisplayNameCard } from './DisplayNameCard.js'
import { EmailSection } from './EmailSection.js'
import { IdentifiersSection } from './IdentifiersSection.js'
import { OrganizationsSection } from './OrganizationsSection.js'
import { SecuritySection } from './SecuritySection.js'
import { SessionActionsSection } from './SessionActionsSection.js'
import {
  PeerIdBadge,
  SessionDetailsHeaderActions,
} from './SessionDetailsHeader.js'
import { SessionsSection } from './SessionsSection.js'
import { accountTitle } from '../account-presentation.js'
import { SessionSyncStatusSummary } from './SessionSyncStatusSummary.js'
import { StorageHealthSection } from '../storage/StorageHealthSection.js'

const LazyLinkDeviceWizard = lazy(async () => {
  const { LinkDeviceWizard } = await import('../setup/LinkDeviceWizard.js')
  return { default: LinkDeviceWizard }
})

export interface SessionDetailsProps {
  onCloseClick?: () => void
  onChangeAccountClick?: () => void
}

// AccountLens is one of the Account Inspector's views: the account and its
// tools, how the person signs in and stays secure, where its data is kept,
// or the account's keys and developer controls.
type AccountLens = 'account' | 'security' | 'storage' | 'advanced'

// describeSessionHeader returns the title and subtitle of the details header.
function describeSessionHeader(
  currentDisplayName: string,
  providerDisplayName: string | undefined,
  providerId: string | undefined,
): { title: string; subtitle: string } {
  const providerLabel =
    providerId === 'local'
      ? 'Local session'
      : providerId === 'spacewave'
        ? 'Cloud account'
        : 'Session'
  return {
    title: currentDisplayName || 'Account settings',
    subtitle: providerDisplayName || providerLabel,
  }
}

// useAccountDisplayName watches the account's friendly display name across both
// local and cloud providers.
function useAccountDisplayName(
  session: Session | null | undefined,
): string | undefined {
  const request = useMemo<WatchDisplayNameRequest>(() => ({}), [])
  const response = useWatchStateRpc(
    useCallback(
      (req: WatchDisplayNameRequest, signal: AbortSignal) =>
        session ? session.watchDisplayName(req, signal) : null,
      [session],
    ),
    request,
    WatchDisplayNameRequest.equals,
    WatchDisplayNameResponse.equals,
  )
  return response?.displayName
}

interface SessionLogoutOptions {
  account: Account | null | undefined
  peerId: string
  root: Root | null | undefined
  sessionIdx: number | null
  onLeave: () => void
}

// useSessionLogout revokes the cloud session, deletes the local session, and
// returns to the session list. It owns the confirmation dialog state.
function useSessionLogout({
  account,
  peerId,
  root,
  sessionIdx,
  onLeave,
}: SessionLogoutOptions) {
  const navigate = useNavigate()
  const [loggingOut, setLoggingOut] = useState(false)
  const [logoutOpen, setLogoutOpen] = useState(false)

  const confirmLogout = async () => {
    if (!account || !peerId || peerId === 'Unknown') return
    setLoggingOut(true)
    await account.selfRevokeSession(peerId).catch(() => {})
    if (root && sessionIdx != null) {
      await root.deleteSession(sessionIdx).catch(() => {})
    }
    onLeave()
    navigate({ path: '/sessions' })
  }

  return { loggingOut, logoutOpen, setLogoutOpen, confirmLogout }
}

// useSessionLock locks a PIN-protected session, or returns to the session
// list when the session has no PIN lock. lock calls onLeave before it opens the
// list, so the account chosen next does not open on its settings.
function useSessionLock(
  session: Session | null | undefined,
  sessionIdx: number | null,
  isPinMode: boolean,
) {
  const navigate = useNavigate()
  const [locking, setLocking] = useState(false)

  const lock = async (onLeave: () => void) => {
    if (!isPinMode) {
      onLeave()
      navigate({ path: '/sessions' })
      return
    }
    if (!session || sessionIdx == null) return
    setLocking(true)
    try {
      await session.lockSession()
    } catch {
      // Session transport may close during lock, but the lock still takes effect.
    }
    onLeave()
    navigate({ path: '/sessions', replace: true })
  }

  return { locking, lock }
}

// SessionDetails displays account/session information and actions.
export function SessionDetails({
  onCloseClick,
  onChangeAccountClick,
}: SessionDetailsProps) {
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  // navigate is the app router. The details panel has its own Router below,
  // so a navigate obtained inside it only moves the panel.
  const navigate = useNavigate()
  const navigateSession = useSessionNavigate()
  const sessionIdx = useSessionIndex() || null
  const ns = useStateNamespace(['session-settings'])
  const rootResource = RootContext.useContext()
  const root = useResourceValue(rootResource)
  const metadata = useSessionMetadata(sessionIdx)

  const lockStateResource = useStreamingResource(
    sessionResource,
    (session, signal) => session.watchLockState({}, signal),
    [],
  )
  const lockState = lockStateResource.value
  const isPinMode = lockState?.mode === SessionLockMode.PIN_ENCRYPTED

  const { sessionInfo, loading, error, providerId, accountId } =
    useSessionInfo(session)
  const accountResource = useMountAccount(providerId, accountId)
  const account = accountResource.value
  const peerId = sessionInfo?.peerId ?? 'Unknown'
  const isLocal = providerId === 'local'

  const [detailsPath, setDetailsPath] = useStateAtom<string>(
    ns,
    'details-path',
    '/',
  )
  const [lens, setLens] = useStateAtom<AccountLens>(ns, 'lens', 'account')
  const { ref: containerRef, density } = useContainerDensity()
  const compact = density === 'compact'
  const currentDisplayName =
    useAccountDisplayName(session) ?? metadata?.displayName ?? ''
  const header = describeSessionHeader(
    currentDisplayName,
    metadata?.providerDisplayName,
    providerId,
  )

  // Only show the transfer button when there are multiple sessions to transfer
  // between.
  const sessionsResource = useSessionList()
  const showTransfer = (sessionsResource.value?.sessions?.length ?? 0) > 1

  const handleCloseDetails = () => {
    setDetailsPath('/')
    onCloseClick?.()
  }

  const logout = useSessionLogout({
    account,
    peerId,
    root,
    sessionIdx,
    onLeave: handleCloseDetails,
  })
  const { locking, lock } = useSessionLock(session, sessionIdx, isPinMode)

  useEffect(() => {
    return () => {
      setDetailsPath('/')
    }
  }, [setDetailsPath])

  const handleLocalDataDeleted = () => {
    toast.success('Account deleted')
    handleCloseDetails()
    navigate({ path: '/sessions', replace: true })
  }

  const handleSettingsNavigate = (path: string) => {
    handleCloseDetails()
    navigateSession({ path })
  }

  if (loading) {
    return <DetailsStatus>Loading session info…</DetailsStatus>
  }

  if (error) {
    return <DetailsStatus destructive>Error: {error.message}</DetailsStatus>
  }

  return (
    <Router
      path={detailsPath}
      onNavigate={(to: To) => setDetailsPath((curr) => resolvePath(curr, to))}
    >
      <Routes fullPath>
        <Route path="/link-device">
          <LazyLinkDeviceWizard exitPath="/" />
        </Route>
        <Route path="/">
          <InspectorLensTabs
            shell={{
              containerRef,
              compact,
              icon: <RxPerson />,
              title: header.title,
              scope: 'Account',
              subtitle: header.subtitle,
              titleAddon:
                peerId !== 'Unknown' && peerId ? (
                  <PeerIdBadge peerId={peerId} />
                ) : undefined,
              actions: (
                <SessionDetailsHeaderActions
                  lockDisabled={!lockState || locking}
                  showLogout={!isLocal}
                  loggingOut={logout.loggingOut}
                  onChangeAccount={() => {
                    handleCloseDetails()
                    onChangeAccountClick?.()
                  }}
                  onLock={() => void lock(handleCloseDetails)}
                  onLogout={() => logout.setLogoutOpen(true)}
                />
              ),
              onClose: onCloseClick && handleCloseDetails,
            }}
            lenses={accountLenses({
              isLocal,
              accountResource,
              session,
              currentDisplayName,
              onNavigateToPath: handleSettingsNavigate,
              onOpenOrganization: (orgId) => {
                if (!orgId) return
                handleSettingsNavigate(`org/${orgId}/`)
              },
              onOpenLinkDevice: () => setDetailsPath('/link-device'),
              actions: (
                <SessionActionsSection
                  session={session}
                  sessionIdx={sessionIdx}
                  isLocal={isLocal}
                  accountName={
                    currentDisplayName ||
                    accountTitle(metadata, sessionIdx ?? 0)
                  }
                  showTransfer={showTransfer}
                  loggingOut={logout.loggingOut}
                  logoutOpen={logout.logoutOpen}
                  onLogoutOpenChange={logout.setLogoutOpen}
                  onLogoutConfirm={() => void logout.confirmLogout()}
                  onUpgradeToCloud={() => handleSettingsNavigate('plan')}
                  onDeleteAccountRedirect={handleCloseDetails}
                  onLocalDataDeleted={handleLocalDataDeleted}
                />
              ),
            })}
            lens={lens}
            onLensChange={setLens}
          />
        </Route>
      </Routes>
    </Router>
  )
}

// DetailsStatus centers a loading or error message in the details panel.
function DetailsStatus({
  destructive,
  children,
}: {
  destructive?: boolean
  children: React.ReactNode
}) {
  return (
    <div className="bg-background-primary flex h-full w-full flex-1 items-center justify-center">
      <div
        className={cn(
          'text-xs select-none',
          destructive ? 'text-destructive' : 'text-foreground-alt',
        )}
      >
        {children}
      </div>
    </div>
  )
}

interface AccountLensesProps {
  isLocal: boolean
  accountResource: Resource<Account>
  session: Session | null | undefined
  currentDisplayName: string
  onNavigateToPath: (path: string) => void
  onOpenOrganization: (orgId: string) => void
  onOpenLinkDevice: () => void
  // actions are the account's tools and deletions, last on the Account lens.
  actions: ReactNode
}

// accountLenses lists the Account Inspector's lenses for a local or cloud
// account. The Security lens of a cloud account shares one dashboard state
// across its sign-in, email, security and sessions sections.
function accountLenses({
  isLocal,
  accountResource,
  session,
  currentDisplayName,
  onNavigateToPath,
  onOpenOrganization,
  onOpenLinkDevice,
  actions,
}: AccountLensesProps): InspectorLens<AccountLens>[] {
  const account = accountResource.value
  const retainStepUp = !isLocal && !!account
  const security = (
    <SecuritySection account={accountResource} retainStepUp={retainStepUp} />
  )
  const sessions = account && (
    <SessionsSection
      account={accountResource}
      isLocal={isLocal}
      retainStepUp={retainStepUp}
      onLinkDeviceClick={onOpenLinkDevice}
    />
  )

  return [
    {
      id: 'account',
      label: 'Account',
      icon: <LuUserCog aria-hidden className="size-3.5" />,
      content: (
        <div className="space-y-6">
          <SessionSyncStatusSummary />
          <DisplayNameCard
            session={session}
            currentDisplayName={currentDisplayName}
          />
          <CodeEditorSection />
          <OrganizationsSection onNavigateToOrganization={onOpenOrganization} />
          <BillingSection
            isLocal={isLocal}
            onNavigateToPath={onNavigateToPath}
          />
          {actions}
        </div>
      ),
    },
    {
      id: 'security',
      label: 'Security',
      icon: <LuShield aria-hidden className="size-3.5" />,
      content:
        !isLocal && account ? (
          <AccountDashboardStateProvider account={accountResource}>
            <div className="space-y-6">
              <AuthMethodsSection
                account={accountResource}
                retainStepUp={retainStepUp}
              />
              <EmailSection />
              {security}
              {sessions}
            </div>
          </AccountDashboardStateProvider>
        ) : (
          <div className="space-y-6">
            {security}
            {sessions}
          </div>
        ),
    },
    {
      id: 'storage',
      label: 'Storage',
      icon: <LuHardDrive aria-hidden className="size-3.5" />,
      content: <StorageHealthSection onNavigateToPath={onNavigateToPath} />,
    },
    {
      id: 'advanced',
      label: 'Advanced',
      icon: <LuCode aria-hidden className="size-3.5" />,
      content: (
        <div className="space-y-6">
          <CryptoKeysSection />
          <IdentifiersSection />
          <DeveloperSection />
        </div>
      ),
    },
  ]
}
