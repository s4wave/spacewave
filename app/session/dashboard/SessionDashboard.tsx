import {
  useCallback,
  useEffect,
  useId,
  useMemo,
  useReducer,
  useRef,
  useState,
} from 'react'
import {
  LuBuilding2,
  LuCheck,
  LuChevronDown,
  LuChevronRight,
  LuDownload,
  LuKeyRound,
  LuLayers,
  LuLink,
  LuLock,
  LuLockOpen,
  LuLogIn,
  LuShieldCheck,
} from 'react-icons/lu'
import { isDesktop } from '@aptre/bldr'
import {
  useResourceValue,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'

import AnimatedLogo from '@s4wave/app/landing/AnimatedLogo.js'
import { useNavLinks } from '@s4wave/app/nav-links.js'
import { usePageNavigate } from '@s4wave/app/routes/usePageNavigate.js'
import { QuickstartCommands } from '@s4wave/app/quickstart/QuickstartCommands.js'
import {
  getQuickstartPath,
  type QuickstartOption,
} from '@s4wave/app/quickstart/options.js'
import { useVisibleQuickstartOptions } from '@s4wave/app/quickstart/useQuickstartOptions.js'
import { NewSpaceStorageChoice } from '@s4wave/app/session/dashboard/NewSpaceStorageChoice.js'
import { useSessionOnboardingState } from '@s4wave/app/session/setup/local-session-onboarding-context.js'
import { SessionLockMode } from '@s4wave/core/session/session.pb.js'
import type { Account } from '@s4wave/sdk/account/account.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { downloadPemFile } from '@s4wave/web/download.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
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
import { cn } from '@s4wave/web/style/utils.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { ExperimentalBadge } from '@s4wave/web/ui/ExperimentalBadge.js'
import { CopyButton } from '@s4wave/web/ui/CopyButton.js'
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandSeparator,
} from '@s4wave/web/ui/command.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'
import { RadioOption } from '@s4wave/web/ui/RadioOption.js'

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

// SessionDashboard displays the main session dashboard page.
// When the session has no spaces (empty state), the dashboard shows a welcome
// state with quickstart CTAs and a "Secure Your Account" section. Cloud
// subscribers additionally see a congrats heading and a create organization
// section.
// Local sessions show quickstart CTAs and the secure account section but no
// congrats heading or organization section.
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
  const navigate = usePageNavigate()
  const isLoading = spaces === undefined
  const isEmpty = spaces?.length === 0
  const quickstartOptions = useVisibleQuickstartOptions()
  const [storage, setStorage] = useState('')

  const goToCommunity = useCallback(() => {
    navigate({ path: '/community' })
  }, [navigate])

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
        {isEmpty && isCloud && !readOnly && <WelcomeHeading />}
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

        {isEmpty && !isLoading && !readOnly && (
          <InlineSecureAccountSection
            accountResource={accountResource}
            session={session}
          />
        )}

        {isEmpty && !isLoading && isCloud && !readOnly && <CreateOrgSection />}
      </div>

      <div className="relative z-10 pb-3 text-center">
        <p className="text-foreground-alt/60 text-xs [@media(pointer:coarse)]:inline-flex [@media(pointer:coarse)]:items-center">
          local-first · encrypted ·{' '}
          <button
            type="button"
            onClick={goToCommunity}
            className="hover:text-foreground cursor-pointer transition-colors [@media(pointer:coarse)]:inline-flex [@media(pointer:coarse)]:min-h-11 [@media(pointer:coarse)]:min-w-11 [@media(pointer:coarse)]:items-center [@media(pointer:coarse)]:justify-center [@media(pointer:coarse)]:px-2"
          >
            community
          </button>
        </p>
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
    { text: 'Release Notes', onClick: nav.changelog },
    { text: 'Support', onClick: nav.support },
    { text: 'Legal', onClick: nav.legal },
  ]

  return (
    <nav className="flex flex-wrap items-center [@media(pointer:coarse)]:justify-center [@media(pointer:coarse)]:gap-x-1">
      {links.map((link, i) => (
        <span key={link.text} className="flex items-center">
          {i > 0 && (
            <span className="text-foreground-alt/60 text-metadata px-1 [@media(pointer:coarse)]:hidden">
              ·
            </span>
          )}
          <NavLink text={link.text} onClick={link.onClick} />
        </span>
      ))}
    </nav>
  )
}

function NavLink({ text, onClick }: { text: string; onClick?: () => void }) {
  const handleNavSelect = useCallback(() => onClick?.(), [onClick])

  return (
    <button
      type="button"
      onClick={handleNavSelect}
      className="text-foreground-alt/60 hover:text-foreground-alt [@media(pointer:coarse)]:text-foreground-alt/70 bg-transparent px-2 py-1 text-xs font-medium tracking-wide whitespace-nowrap uppercase transition-colors [@media(pointer:coarse)]:min-h-11 [@media(pointer:coarse)]:min-w-11"
    >
      {text}
    </button>
  )
}

// WelcomeHeading renders a congrats message for new cloud subscribers.
function WelcomeHeading() {
  return (
    <div className="mb-6 text-center">
      <h1 className="text-foreground text-2xl font-semibold tracking-wide">
        Welcome to Spacewave!
      </h1>
      <p className="text-foreground-alt mt-2 text-sm">
        Your subscription is active. Create your first space to get started.
      </p>
    </div>
  )
}

// LockState contains the coupled lock-mode UI inputs that transition together
// under each user action in the lock setup flow.
interface LockState {
  mode: 'auto' | 'pin'
  pin: string
  confirmPin: string
  error: string | null
}

type LockAction =
  | { type: 'set-mode'; mode: 'auto' | 'pin' }
  | { type: 'set-pin'; pin: string }
  | { type: 'set-confirm-pin'; confirmPin: string }
  | { type: 'set-error'; error: string | null }

const initialLockState: LockState = {
  mode: 'auto',
  pin: '',
  confirmPin: '',
  error: null,
}

function lockReducer(state: LockState, action: LockAction): LockState {
  switch (action.type) {
    case 'set-mode':
      return { ...state, mode: action.mode, error: null }
    case 'set-pin':
      return { ...state, pin: action.pin, error: null }
    case 'set-confirm-pin':
      return { ...state, confirmPin: action.confirmPin, error: null }
    case 'set-error':
      return { ...state, error: action.error }
  }
}

// InlineSecureAccountSection renders PEM download and PIN setup inline
// on the dashboard welcome state. It updates local session onboarding
// completion when actions are completed.
function InlineSecureAccountSection(props: {
  accountResource?: Resource<Account | null>
  session?: Session
}) {
  const passwordInputId = useId()
  const pinInputId = useId()
  const confirmPinInputId = useId()
  const onboarding = useSessionOnboardingState()

  const [password, setPassword] = useState('')
  const [downloading, setDownloading] = useState(false)
  const [pemError, setPemError] = useState<string | null>(null)

  const [lock, dispatchLock] = useReducer(lockReducer, initialLockState)
  const [savingLock, setSavingLock] = useState(false)

  const account = props.accountResource?.value
  const session = props.session

  const handleDownloadPem = useCallback(async () => {
    if (!account) return
    if (!password) {
      setPemError('Password is required to generate a backup key')
      return
    }
    setDownloading(true)
    setPemError(null)
    try {
      const resp = await account.generateBackupKey({
        credential: {
          credential: { case: 'password' as const, value: password },
        },
      })
      const pemData = resp.pemData
      if (!pemData || pemData.length === 0) {
        setPemError('No PEM data returned')
        return
      }

      downloadPemFile(pemData)

      onboarding.markBackupComplete()
      setPassword('')
      toast.success('Backup key downloaded')
    } catch (err) {
      const msg =
        err instanceof Error ? err.message : 'Failed to generate backup key'
      setPemError(msg)
    } finally {
      setDownloading(false)
    }
  }, [account, password, onboarding])

  const handleSetLockMode = useCallback(async () => {
    if (lock.mode === 'pin') {
      if (lock.pin.length < 4) {
        dispatchLock({
          type: 'set-error',
          error: 'PIN must be at least 4 digits',
        })
        return
      }
      if (lock.pin !== lock.confirmPin) {
        dispatchLock({ type: 'set-error', error: 'PINs do not match' })
        return
      }
    }
    dispatchLock({ type: 'set-error', error: null })
    setSavingLock(true)
    try {
      if (session) {
        const mode =
          lock.mode === 'pin'
            ? SessionLockMode.PIN_ENCRYPTED
            : SessionLockMode.AUTO_UNLOCK
        const pinBytes =
          lock.mode === 'pin' ? new TextEncoder().encode(lock.pin) : undefined
        await session.setLockMode(mode, pinBytes)
      }
      onboarding.markLockComplete()
      toast.success('Lock mode set')
    } catch (err) {
      dispatchLock({
        type: 'set-error',
        error: err instanceof Error ? err.message : 'Failed to set lock mode',
      })
    } finally {
      setSavingLock(false)
    }
  }, [session, lock.mode, lock.pin, lock.confirmPin, onboarding])

  return (
    <div className="mt-4 w-full max-w-md">
      <div className="border-ui-outline/50 rounded-lg border p-4">
        <h2 className="text-foreground mb-3 flex items-center gap-2 text-sm font-medium">
          <LuShieldCheck className="size-4" />
          Secure Your Account
        </h2>
        <div className="space-y-4">
          {onboarding.onboarding.backupComplete ? (
            <div className="text-foreground-alt flex items-center gap-2 px-3 py-2 text-sm">
              <LuCheck className="text-brand size-4 shrink-0" />
              <span>Backup key downloaded</span>
            </div>
          ) : (
            <div className="space-y-3">
              <div className="flex items-start gap-3">
                <div className="bg-brand/10 flex size-8 shrink-0 items-center justify-center rounded-lg">
                  <LuDownload className="text-brand size-4" />
                </div>
                <div>
                  <p className="text-foreground text-sm font-medium">
                    Download a backup key
                  </p>
                  <p className="text-foreground-alt mt-0.5 text-xs leading-relaxed">
                    A backup key gives you a second way to recover your account
                    if you lose your password.
                  </p>
                </div>
              </div>
              <div>
                <label
                  htmlFor={passwordInputId}
                  className="text-foreground-alt mb-1.5 block text-xs select-none"
                >
                  Account password
                </label>
                <input
                  id={passwordInputId}
                  type="password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  placeholder="Enter your password"
                  className={cn(
                    'border-foreground/20 bg-background/30 text-foreground placeholder:text-foreground-alt/60 w-full rounded-md border px-3 py-2 text-sm transition-colors outline-none',
                    'focus:border-brand/50',
                  )}
                />
              </div>
              <button
                type="button"
                onClick={() => void handleDownloadPem()}
                disabled={downloading || !account || !password}
                className={cn(
                  'group w-full rounded-md border transition-all duration-300',
                  'border-brand/30 bg-brand/10 hover:bg-brand/20',
                  'disabled:cursor-not-allowed disabled:opacity-50',
                  'flex h-9 items-center justify-center gap-2',
                )}
              >
                <LuDownload className="text-foreground size-3.5" />
                <span className="text-foreground text-sm">
                  {downloading ? 'Generating…' : 'Download backup .pem'}
                </span>
              </button>
              {pemError && (
                <p className="text-destructive text-xs">{pemError}</p>
              )}
            </div>
          )}

          <div className="border-ui-outline/30 border-t" />

          {onboarding.onboarding.lockComplete ? (
            <div className="text-foreground-alt flex items-center gap-2 px-3 py-2 text-sm">
              <LuCheck className="text-brand size-4 shrink-0" />
              <span>Session lock configured</span>
            </div>
          ) : (
            <div className="space-y-3">
              <div className="flex items-start gap-3">
                <div className="bg-brand/10 flex size-8 shrink-0 items-center justify-center rounded-lg">
                  <LuKeyRound className="text-brand size-4" />
                </div>
                <div>
                  <p className="text-foreground text-sm font-medium">
                    Set up session lock
                  </p>
                  <p className="text-foreground-alt mt-0.5 text-xs leading-relaxed">
                    Controls how your session key is protected when the app is
                    closed.
                  </p>
                </div>
              </div>
              <div className="space-y-2">
                <RadioOption
                  selected={lock.mode === 'auto'}
                  onSelect={() =>
                    dispatchLock({ type: 'set-mode', mode: 'auto' })
                  }
                  icon={<LuLockOpen className="size-4" />}
                  label="Auto-unlock"
                  description="Anyone using this device can open this account."
                />
                <RadioOption
                  selected={lock.mode === 'pin'}
                  onSelect={() =>
                    dispatchLock({ type: 'set-mode', mode: 'pin' })
                  }
                  icon={<LuLock className="size-4" />}
                  label="PIN lock"
                  description="Asks for the PIN when the app starts and after Lock."
                />
              </div>
              {lock.mode === 'pin' && (
                <div className="space-y-2">
                  <div>
                    <label
                      htmlFor={pinInputId}
                      className="text-foreground-alt mb-1.5 block text-xs select-none"
                    >
                      PIN
                    </label>
                    <input
                      id={pinInputId}
                      type="password"
                      value={lock.pin}
                      onChange={(e) =>
                        dispatchLock({ type: 'set-pin', pin: e.target.value })
                      }
                      placeholder="Enter PIN"
                      className={cn(
                        'border-foreground/20 bg-background/30 text-foreground placeholder:text-foreground-alt/60 w-full rounded-md border px-3 py-2 text-sm transition-colors outline-none',
                        'focus:border-brand/50',
                      )}
                    />
                  </div>
                  <div>
                    <label
                      htmlFor={confirmPinInputId}
                      className="text-foreground-alt mb-1.5 block text-xs select-none"
                    >
                      Confirm PIN
                    </label>
                    <input
                      id={confirmPinInputId}
                      type="password"
                      value={lock.confirmPin}
                      onChange={(e) =>
                        dispatchLock({
                          type: 'set-confirm-pin',
                          confirmPin: e.target.value,
                        })
                      }
                      placeholder="Confirm PIN"
                      className={cn(
                        'border-foreground/20 bg-background/30 text-foreground placeholder:text-foreground-alt/60 w-full rounded-md border px-3 py-2 text-sm transition-colors outline-none',
                        'focus:border-brand/50',
                        lock.confirmPin.length > 0 &&
                          lock.pin !== lock.confirmPin &&
                          'border-destructive/50',
                      )}
                    />
                  </div>
                </div>
              )}
              <button
                type="button"
                onClick={() => void handleSetLockMode()}
                disabled={savingLock}
                className={cn(
                  'group w-full rounded-md border transition-all duration-300',
                  'border-brand/30 bg-brand/10 hover:bg-brand/20',
                  'disabled:cursor-not-allowed disabled:opacity-50',
                  'flex h-9 items-center justify-center gap-2',
                )}
              >
                <span className="text-foreground text-sm">
                  {savingLock ? 'Saving…' : 'Set lock mode'}
                </span>
              </button>
              {lock.error && (
                <p className="text-destructive text-xs">{lock.error}</p>
              )}
            </div>
          )}
        </div>
      </div>
    </div>
  )
}

// CreateOrgSection renders a prompt to create an organization.
// The section is only shown for cloud subscribers in the welcome state.
function CreateOrgSection() {
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const [orgName, setOrgName] = useState('')
  const [creating, setCreating] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [created, setCreated] = useState(false)

  const handleCreate = useCallback(async () => {
    if (!session || !orgName.trim()) return
    setCreating(true)
    setError(null)
    try {
      await session.spacewave.createOrganization(orgName.trim())
      setCreated(true)
      toast.success('Organization created')
    } catch (err) {
      setError(
        err instanceof Error ? err.message : 'Failed to create organization',
      )
    } finally {
      setCreating(false)
    }
  }, [session, orgName])

  if (created) {
    return (
      <div className="mt-4 w-full max-w-md">
        <div className="border-ui-outline/50 rounded-lg border p-4">
          <div className="text-foreground-alt flex items-center gap-2 text-sm">
            <LuCheck className="text-brand size-4 shrink-0" />
            <span>Organization created</span>
          </div>
        </div>
      </div>
    )
  }

  return (
    <div className="mt-4 w-full max-w-md">
      <div className="border-ui-outline/50 rounded-lg border p-4">
        <h2 className="text-foreground mb-3 flex items-center gap-2 text-sm font-medium">
          <LuBuilding2 className="size-4" />
          Create an Organization
        </h2>
        <p className="text-foreground-alt mb-3 text-xs leading-relaxed">
          Organizations let you collaborate with others and manage shared
          resources.
        </p>
        <div className="space-y-3">
          <input
            type="text"
            value={orgName}
            onChange={(e) => setOrgName(e.target.value)}
            placeholder="Organization name"
            aria-label="Organization name"
            className={cn(
              'border-foreground/20 bg-background/30 text-foreground placeholder:text-foreground-alt/60 w-full rounded-md border px-3 py-2 text-sm transition-colors outline-none',
              'focus:border-brand/50',
            )}
          />
          <button
            type="button"
            onClick={() => void handleCreate()}
            disabled={creating || !orgName.trim()}
            className={cn(
              'group w-full rounded-md border transition-all duration-300',
              'border-brand/30 bg-brand/10 hover:bg-brand/20',
              'disabled:cursor-not-allowed disabled:opacity-50',
              'flex h-9 items-center justify-center gap-2',
            )}
          >
            <LuBuilding2 className="text-foreground size-3.5" />
            <span className="text-foreground text-sm">
              {creating ? 'Creating…' : 'Create organization'}
            </span>
          </button>
          {error && <p className="text-destructive text-xs">{error}</p>}
        </div>
      </div>
    </div>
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
          iconTone="muted"
          label="Join Space"
          sublabel="Join a shared space via invite code or link"
          onSelect={() => navigate({ path: './join' })}
        />
        <DashboardItem
          value="join-link-device"
          icon={LuLink}
          iconTone="muted"
          label="Link a device"
          sublabel="Use this account on another device"
          onSelect={handleLinkDevice}
        />
      </CommandGroup>
      <CommandSeparator variant="subtle" />
    </>
  )
}

interface DashboardQuickstartGroupsProps {
  primaryQuickstart: QuickstartOption | undefined
  blankSpaceQuickstart: QuickstartOption | undefined
  browseQuickstartOptions: QuickstartOption[]
  onSelect: (option: QuickstartOption) => void
}

// DashboardQuickstartGroups renders the guided starts shown before any Space
// exists in the session.
function DashboardQuickstartGroups({
  primaryQuickstart,
  blankSpaceQuickstart,
  browseQuickstartOptions,
  onSelect,
}: DashboardQuickstartGroupsProps) {
  return (
    <>
      {primaryQuickstart && (
        <CommandGroup heading="Continue" variant="compact">
          <DashboardItem
            value={`continue-${primaryQuickstart.id}`}
            icon={primaryQuickstart.icon}
            iconTone="brand"
            label={primaryQuickstart.name}
            sublabel={primaryQuickstart.description}
            keywords={
              primaryQuickstart.keywords && [...primaryQuickstart.keywords]
            }
            experimental={
              'experimental' in primaryQuickstart &&
              !!primaryQuickstart.experimental
            }
            onSelect={() => onSelect(primaryQuickstart)}
          />
        </CommandGroup>
      )}

      {blankSpaceQuickstart &&
        blankSpaceQuickstart.id !== primaryQuickstart?.id && (
          <CommandGroup heading="Other starts" variant="compact">
            <DashboardItem
              value={`create-${blankSpaceQuickstart.id}`}
              icon={blankSpaceQuickstart.icon}
              iconTone="muted"
              label={blankSpaceQuickstart.name}
              sublabel={blankSpaceQuickstart.description}
              keywords={
                blankSpaceQuickstart.keywords && [
                  ...blankSpaceQuickstart.keywords,
                ]
              }
              experimental={
                'experimental' in blankSpaceQuickstart &&
                !!blankSpaceQuickstart.experimental
              }
              onSelect={() => onSelect(blankSpaceQuickstart)}
            />
          </CommandGroup>
        )}

      {browseQuickstartOptions.length > 0 && (
        <CommandGroup heading="Browse templates" variant="compact">
          {browseQuickstartOptions.map((option) => (
            <DashboardItem
              key={option.id}
              value={`create-${option.id}`}
              icon={option.icon}
              iconTone="muted"
              label={option.name}
              sublabel={option.description}
              keywords={option.keywords && [...option.keywords]}
              experimental={'experimental' in option && !!option.experimental}
              onSelect={() => onSelect(option)}
            />
          ))}
        </CommandGroup>
      )}
    </>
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
            <SectionHeading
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
            <SectionHeading
              label={org.displayName}
              count={spaces.length}
              onLabelClick={() => navigate({ path: `./org/${org.id}` })}
            />
          }
          variant="compact"
        >
          {spaces.length === 0 ? (
            <div className="text-foreground-alt/60 px-2 py-3 text-center text-xs">
              No spaces yet
            </div>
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

      {createQuickstartOptions.length > 0 && (
        <CommandGroup heading="Create" variant="compact">
          {createQuickstartOptions.map((option) => (
            <DashboardItem
              key={option.id}
              value={`create-${option.id}`}
              icon={option.icon}
              iconTone="muted"
              label={option.name}
              sublabel={option.description}
              keywords={option.keywords && [...option.keywords]}
              experimental={'experimental' in option && !!option.experimental}
              onSelect={() => onQuickstartSelect(option)}
            />
          ))}
        </CommandGroup>
      )}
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
      sublabel={getSpaceSourceLabel(space.source)}
      identifier={space.id}
      orgName={orgName}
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

  const primaryQuickstart =
    createQuickstartOptions.find((opt) => opt.id === 'drive') ??
    createQuickstartOptions[0]
  const blankSpaceQuickstart = createQuickstartOptions.find(
    (opt) => opt.id === 'space',
  )
  const browseQuickstartOptions = createQuickstartOptions.filter(
    (opt) =>
      opt.id !== primaryQuickstart?.id && opt.id !== blankSpaceQuickstart?.id,
  )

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
      label={hasSpaces ? 'Search spaces' : 'Get started'}
      variant="dashboard"
    >
      <CommandInput
        ref={inputRef}
        variant="dashboard"
        placeholder={hasSpaces ? 'Search spaces...' : 'Get started...'}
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
              <LoadingInline label="Loading spaces" tone="muted" size="sm" />
            </div>
          ) : (
            'No results'
          )}
        </CommandEmpty>

        <DashboardJoinGroup />

        {isEmpty ? (
          <DashboardQuickstartGroups
            primaryQuickstart={primaryQuickstart}
            blankSpaceQuickstart={blankSpaceQuickstart}
            browseQuickstartOptions={browseQuickstartOptions}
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
          className="border-foreground/8 bg-background-card/80 text-foreground-alt/60 micro-ten flex h-7 shrink-0 items-center justify-center gap-1 border-t select-none"
        >
          <LuChevronDown className="size-3" />
          Scroll to see all {recentSpaces.length} spaces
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

function getSpaceSourceLabel(source: string | undefined): string {
  switch (source) {
    case 'created':
      return 'Owned Space'
    case 'shared':
      return 'Shared Space'
    default:
      return 'Space'
  }
}

function SectionHeading(props: {
  label: string
  count?: number
  onLabelClick?: () => void
  actionLabel?: string
  onAction?: () => void
}) {
  const labelNode = (
    <>
      {props.label}
      {props.count !== undefined && props.count > 0 && (
        <span className="text-foreground-alt/60 ml-1.5 font-normal">
          {props.count}
        </span>
      )}
    </>
  )
  return (
    <span className="flex w-full items-center justify-between">
      {props.onLabelClick ? (
        <button
          type="button"
          onClick={(e) => {
            e.stopPropagation()
            props.onLabelClick?.()
          }}
          className="hover:text-foreground cursor-pointer transition-colors"
        >
          {labelNode}
        </button>
      ) : (
        <span>{labelNode}</span>
      )}
      {props.actionLabel && props.onAction && (
        <button
          type="button"
          onClick={(e) => {
            e.stopPropagation()
            props.onAction?.()
          }}
          className="text-brand/70 hover:text-brand cursor-pointer text-xs font-medium tracking-normal normal-case transition-colors"
        >
          + {props.actionLabel}
        </button>
      )}
    </span>
  )
}

type IconTone = 'brand' | 'muted'

const iconToneClasses: Record<IconTone, { icon: string; bg: string }> = {
  brand: {
    icon: 'text-brand',
    bg: 'bg-brand/10 group-data-[selected=true]:bg-brand/20',
  },
  muted: {
    icon: 'text-foreground-alt',
    bg: 'bg-foreground/5 group-data-[selected=true]:bg-foreground/10',
  },
}

// IconButton renders the lozenge-shaped icon container shared by every
// DashboardItem row.
function IconButton({
  icon: Icon,
  tone,
}: {
  icon: React.ComponentType<{ className?: string }>
  tone: IconTone
}) {
  const tones = iconToneClasses[tone]
  return (
    <div
      className={cn(
        'flex size-7 shrink-0 items-center justify-center rounded-md transition-colors',
        tones.bg,
      )}
    >
      <Icon className={cn('size-3.5', tones.icon)} />
    </div>
  )
}

interface DashboardItemProps {
  value: string
  icon: React.ComponentType<{ className?: string }>
  iconTone: IconTone
  label: string
  sublabel?: string
  experimental?: boolean
  identifier?: string
  orgName?: string
  onSelect: () => void
  keywords?: string[]
}

function DashboardItem({
  value,
  icon,
  iconTone,
  label,
  sublabel,
  identifier,
  experimental,
  orgName,
  onSelect,
  keywords,
}: DashboardItemProps) {
  const item = (
    <CommandItem
      value={value}
      keywords={keywords}
      variant={identifier ? 'dashboardIdentifier' : 'dashboard'}
      className={identifier ? 'mx-0' : 'mx-1'}
      onSelect={onSelect}
    >
      <IconButton icon={icon} tone={iconTone} />
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-1.5">
          <div className="text-foreground truncate text-sm font-medium">
            {label}
          </div>
          {orgName && (
            <span className="bg-foreground/8 text-foreground-alt/60 shrink-0 rounded px-1 py-0.5 text-xs leading-none font-medium">
              {orgName}
            </span>
          )}
          {experimental && <ExperimentalBadge />}
        </div>
        {(sublabel || identifier) && (
          <div className="flex min-w-0 items-center gap-1.5">
            {sublabel && (
              <div className="text-foreground-alt/60 truncate text-xs">
                {sublabel}
              </div>
            )}
            {identifier && (
              <span
                className="text-foreground-alt/60 max-w-28 truncate font-mono text-xs"
                title={identifier}
              >
                {identifier}
              </span>
            )}
          </div>
        )}
      </div>
      <LuChevronRight className="text-foreground-alt/40 group-data-[selected=true]:text-foreground-alt size-4 shrink-0 transition-colors" />
    </CommandItem>
  )

  if (!identifier) return item

  return (
    <div className="relative mx-1 hidden has-[[cmdk-item]]:block">
      {item}
      <CopyButton
        text={identifier}
        label={`Copy ${label} ID`}
        variant="toolbar"
        className="fine-pointer:right-2 fine-pointer:size-7 absolute top-1/2 right-1 size-11 -translate-y-1/2"
      />
    </div>
  )
}
