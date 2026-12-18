import {
  useCallback,
  useState,
  type ComponentProps,
  type ReactNode,
} from 'react'
import {
  LuChevronDown,
  LuFolderOpen,
  LuHardDrive,
  LuTrash2,
  LuTriangleAlert,
  LuUser,
  LuUserPlus,
} from 'react-icons/lu'
import { isDesktop } from '@aptre/bldr'

import { useAddSpaceRootAlias } from '@s4wave/app/hooks/useAddSpaceRootAlias.js'
import { useSpaceRootAliases } from '@s4wave/app/hooks/useSpaceRootAliases.js'
import { useSpaceRootRuntime } from '@s4wave/app/hooks/useSpaceRootRuntime.js'
import { useSessionMetadata } from '@s4wave/app/hooks/useSessionMetadata.js'
import { useSessionAccountStatuses } from '@s4wave/app/hooks/useSessionAccountStatuses.js'
import {
  isSessionOpenable,
  useAllSessionList,
} from '@s4wave/app/hooks/useSessionList.js'
import { useSelectAccount } from '@s4wave/app/hooks/useSelectAccount.js'
import { useNavigate } from '@s4wave/web/router/router-context.js'
import { NavigatePath } from '@s4wave/web/router/NavigatePath.js'
import AnimatedLogo from '@s4wave/app/landing/AnimatedLogo.js'
import { BackButton } from '@s4wave/web/ui/BackButton.js'
import { Button } from '@s4wave/web/ui/button.js'
import {
  LauncherGroup,
  LauncherPanel,
  LauncherRow,
  LauncherRowButton,
  LauncherRowText,
} from '@s4wave/web/ui/launcher.js'
import { LoadingCard } from '@s4wave/web/ui/loading/LoadingCard.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import { cn } from '@s4wave/web/style/utils.js'
import { ProviderAccountStatus } from '@s4wave/core/provider/provider.pb.js'
import type { SessionListEntry } from '@s4wave/core/session/session.pb.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { useRootResource } from '@s4wave/web/hooks/useRootResource.js'
import {
  SpaceRootRuntimeStatus,
  SpaceRootStatus,
  type SpaceRootRuntimeSession,
  type SpaceRootAliasRecord,
  type WatchSpaceRootRuntimeResponse,
} from '@s4wave/sdk/root/root.pb.js'

import { AccountRow } from './AccountRow.js'
import { accountRowState } from './account-row-state.js'
import { accountDescription, accountTitle } from './account-presentation.js'
import { useDisplayNameEditor } from './display-name-editor.js'

// SessionSelector displays a full-page session picker for users with multiple sessions.
export function SessionSelector() {
  const resource = useAllSessionList()
  const rootAliases = useSpaceRootAliases()
  const addRootAlias = useAddSpaceRootAlias()
  const accountStatuses = useSessionAccountStatuses()
  const navigate = useNavigate()
  const sessions = resource.value?.sessions ?? []
  const rootRecords = rootAliases.value?.records ?? []
  // undefined means the user has not chosen a root. null means every root
  // is closed.
  const [chosenRootAliasId, setChosenRootAliasId] = useState<
    string | null | undefined
  >(undefined)
  // Without local sessions, the first ready root opens by default.
  const selectedRootAliasId =
    chosenRootAliasId !== undefined
      ? chosenRootAliasId
      : sessions.length === 0
        ? (rootRecords.find(isRootAliasReady)?.aliasId ?? null)
        : null
  const selectedRootRuntime = useSpaceRootRuntime(selectedRootAliasId)

  const handleAddAccount = useCallback(() => {
    navigate({ path: '/login' })
  }, [navigate])

  const handleHome = useCallback(() => {
    navigate({ path: '/landing' })
  }, [navigate])

  if (resource.loading || (sessions.length === 0 && rootAliases.loading)) {
    return (
      <SessionSelectorStatus
        view={{
          state: 'loading',
          title: 'Loading sessions',
          detail: 'Reading available sessions from the provider.',
        }}
      />
    )
  }

  if (resource.error) {
    return (
      <SessionSelectorStatus
        view={{
          state: 'error',
          title: 'Failed to load sessions',
          error: resource.error.message,
          onRetry: resource.retry,
        }}
      />
    )
  }

  if (sessions.length === 0 && rootRecords.length === 0) {
    return <NavigatePath to="/landing" replace />
  }

  return (
    <div
      className="bg-background-landing relative flex h-full w-full flex-col overflow-x-hidden overflow-y-auto"
      data-testid="session-selector"
    >
      <BackButton floating onClick={handleHome}>
        Home
      </BackButton>

      <div className="relative z-10 flex min-h-full flex-1 flex-col items-center justify-center gap-6 px-4 py-12">
        <AnimatedLogo followMouse={true} />

        <LauncherPanel
          className="w-full max-w-xl"
          prompt={
            sessions.length > 0
              ? 'Choose an account to continue'
              : 'Choose an account in a state root'
          }
        >
          {sessions.length > 0 && (
            <LauncherGroup heading="Accounts">
              {sessions.map((session) =>
                isSessionOpenable(session) ? (
                  <SessionCard
                    key={session.sessionIndex}
                    session={session}
                    accountStatus={accountStatuses.get(
                      session.sessionIndex ?? 0,
                    )}
                  />
                ) : (
                  <DeletingSessionCard
                    key={session.sessionIndex}
                    session={session}
                  />
                ),
              )}
            </LauncherGroup>
          )}

          <StateRootList
            records={rootRecords}
            selectedAliasId={selectedRootAliasId}
            selectedRuntime={selectedRootRuntime.value}
            onOpenChange={setChosenRootAliasId}
          />

          <SelectorActions
            addRootAlias={addRootAlias}
            onAddAccount={handleAddAccount}
            onRootAdded={setChosenRootAliasId}
          />
        </LauncherPanel>

        <p className="text-foreground-alt text-xs">
          local-first, end-to-end encrypted
        </p>
      </div>
    </div>
  )
}

// SessionSelectorStatus renders a centered loading or error card.
function SessionSelectorStatus(props: {
  view: ComponentProps<typeof LoadingCard>['view']
}) {
  return (
    <div className="bg-background-landing flex h-full w-full flex-1 items-center justify-center p-6">
      <div className="w-full max-w-sm">
        <LoadingCard view={props.view} />
      </div>
    </div>
  )
}

// StateRootList renders the configured state roots, opening the selected one.
function StateRootList(props: {
  records: SpaceRootAliasRecord[]
  selectedAliasId: string | null
  selectedRuntime?: WatchSpaceRootRuntimeResponse | null
  onOpenChange: (aliasId: string | null) => void
}) {
  const { records, selectedAliasId } = props
  if (records.length === 0) return null

  return (
    <LauncherGroup heading="State roots">
      {records.map((record) => (
        <SpaceRootCard
          key={record.aliasId}
          record={record}
          open={record.aliasId === selectedAliasId}
          runtime={
            record.aliasId === selectedAliasId ? props.selectedRuntime : null
          }
          onOpenChange={props.onOpenChange}
        />
      ))}
    </LauncherGroup>
  )
}

// SelectorActions renders the rows that add an account or a state root.
// onRootAdded receives the alias of a newly added state root.
function SelectorActions(props: {
  addRootAlias: ReturnType<typeof useAddSpaceRootAlias>
  onAddAccount: () => void
  onRootAdded: (aliasId: string) => void
}) {
  const { addRootAlias, onRootAdded } = props

  return (
    <LauncherGroup heading="Add">
      <LauncherRow icon={LuUserPlus}>
        <LauncherRowButton onClick={props.onAddAccount}>
          <LauncherRowText
            title="Add account"
            detail="Sign in or create another account"
          />
        </LauncherRowButton>
      </LauncherRow>
      <LauncherRow icon={LuFolderOpen}>
        <LauncherRowButton
          onClick={() => {
            void addRootAlias.add().then((aliasId) => {
              if (aliasId) onRootAdded(aliasId)
            })
          }}
          disabled={!addRootAlias.canAdd}
        >
          <LauncherRowText
            title="Open a local state root"
            detail={
              !isDesktop
                ? 'Available in the desktop app'
                : addRootAlias.adding
                  ? 'Choose a .spacewave directory'
                  : 'Add an existing .spacewave directory'
            }
          />
        </LauncherRowButton>
      </LauncherRow>
    </LauncherGroup>
  )
}

// SpaceRootCard renders a configured state root and, when open, its accounts.
export function SpaceRootCard(props: {
  record: SpaceRootAliasRecord
  open: boolean
  runtime?: WatchSpaceRootRuntimeResponse | null
  onOpenChange: (aliasId: string | null) => void
}) {
  const { record, open, runtime, onOpenChange } = props
  const rootResource = useRootResource()
  const root = rootResource.value
  const [removing, setRemoving] = useState(false)
  const ready = isRootAliasReady(record)
  const aliasId = record.aliasId ?? ''

  const handleRemove = useCallback(async () => {
    if (!root || !aliasId || removing) return
    setRemoving(true)
    try {
      await root.removeSpaceRootAlias(aliasId)
      if (open) onOpenChange(null)
    } catch (err) {
      toast.error('Could not remove state root', { description: String(err) })
    } finally {
      setRemoving(false)
    }
  }, [aliasId, onOpenChange, open, removing, root])

  const handleToggle = useCallback(() => {
    if (!ready || !aliasId) return
    onOpenChange(open ? null : aliasId)
  }, [aliasId, onOpenChange, open, ready])

  const text = (
    <LauncherRowText
      title={record.displayName || aliasId}
      detail={record.statusMessage || record.native?.path}
      warning={!ready}
    />
  )

  return (
    <div data-testid="space-root-card">
      <LauncherRow
        icon={ready ? LuHardDrive : LuTriangleAlert}
        warning={!ready}
        trailing={
          <>
            {ready && (
              <LuChevronDown
                aria-hidden
                className={cn(
                  'text-foreground-alt/60 size-4 transition-transform',
                  !open && '-rotate-90',
                )}
              />
            )}
            <Button
              onClick={() => {
                void handleRemove()
              }}
              disabled={!root || removing}
              aria-label="Remove state root"
              variant="muted"
              size="iconSm"
            >
              <LuTrash2 aria-hidden className="icon-stroke-thin size-4" />
            </Button>
          </>
        }
      >
        {ready ? (
          <LauncherRowButton onClick={handleToggle} aria-expanded={open}>
            {text}
          </LauncherRowButton>
        ) : (
          text
        )}
      </LauncherRow>
      {open && <SpaceRootAccounts runtime={runtime} />}
    </div>
  )
}

// isRootAliasReady reports whether a configured root can be opened.
function isRootAliasReady(record: SpaceRootAliasRecord): boolean {
  return (
    record.status === SpaceRootStatus.SpaceRootStatus_READY ||
    record.status === SpaceRootStatus.SpaceRootStatus_UNKNOWN
  )
}

// SpaceRootAccounts renders the accounts served by an open state root,
// indented under the root's row so they line up with its title.
function SpaceRootAccounts(props: {
  runtime?: WatchSpaceRootRuntimeResponse | null
}) {
  const runtime = props.runtime
  const status = runtime?.status

  if (status === SpaceRootRuntimeStatus.SpaceRootRuntimeStatus_ERROR) {
    return (
      <SpaceRootNote className="text-warning">
        <LuTriangleAlert aria-hidden className="size-3.5 shrink-0" />
        {runtime?.error || 'State root unavailable'}
      </SpaceRootNote>
    )
  }
  if (status !== SpaceRootRuntimeStatus.SpaceRootRuntimeStatus_READY) {
    return (
      <SpaceRootNote>
        <Spinner size="sm" />
        {status === SpaceRootRuntimeStatus.SpaceRootRuntimeStatus_STARTING
          ? 'Starting the state root daemon'
          : 'Connecting to the state root'}
      </SpaceRootNote>
    )
  }

  const runtimeSessions = runtime?.runtimeSessions?.length
    ? runtime.runtimeSessions
    : (runtime?.sessions ?? []).map((session): SpaceRootRuntimeSession => ({
        session,
      }))
  if (runtimeSessions.length === 0) {
    return <SpaceRootNote>No accounts in this state root.</SpaceRootNote>
  }

  return (
    <ul className="border-foreground/8 mr-5 mb-1.5 ml-9.5 border-l pl-7.25">
      {runtimeSessions.map((runtimeSession) => (
        <SpaceRootAccount
          key={runtimeSession.session?.sessionIndex}
          runtimeSession={runtimeSession}
        />
      ))}
    </ul>
  )
}

// SpaceRootNote is a status line under an open state root.
function SpaceRootNote(props: { className?: string; children: ReactNode }) {
  return (
    <div
      className={cn(
        'text-foreground-alt mr-5 mb-1.5 ml-17 flex items-center gap-2 py-1 text-xs',
        props.className,
      )}
    >
      {props.children}
    </div>
  )
}

// SpaceRootAccount renders one account in a state root and names its spaces.
function SpaceRootAccount(props: { runtimeSession: SpaceRootRuntimeSession }) {
  const { runtimeSession } = props
  const meta = runtimeSession.metadata
  const spaces = runtimeSession.spaces ?? []
  const spaceNames = spaces
    .map((space) => space.spaceMeta?.name || 'Untitled space')
    .join(', ')

  return (
    <li className="text-foreground-alt py-1">
      <LauncherRowText
        title={accountTitle(meta, runtimeSession.session?.sessionIndex ?? 0)}
        detail={
          spaces.length === 0
            ? 'No spaces'
            : `${spaces.length === 1 ? '1 space' : `${spaces.length} spaces`}: ${spaceNames}`
        }
      />
      {runtimeSession.error && (
        <div className="text-warning text-xs">{runtimeSession.error}</div>
      )}
    </li>
  )
}

// SessionCard renders a single session entry in the selector list, and names
// an unnamed local account in place.
function SessionCard(props: {
  session: SessionListEntry
  accountStatus?: ProviderAccountStatus
}) {
  const selectAccount = useSelectAccount()
  const root = useRootResource().value
  const meta = useSessionMetadata(props.session.sessionIndex ?? null)
  const sessionRef = props.session.sessionRef
  const sessionIndex = props.session.sessionIndex ?? 0

  // Mount the session only for the write, and release it after the write.
  const setName = useCallback(
    async (displayName: string) => {
      if (!root || !sessionRef) throw new Error('The account is not ready')
      using session = await root.mountSession({ sessionRef })
      await session.setDisplayName(displayName)
    },
    [root, sessionRef],
  )
  const editor = useDisplayNameEditor(meta?.displayName ?? '', setName)

  const handleSelect = useCallback(() => {
    if (sessionIndex) selectAccount(sessionIndex)
  }, [selectAccount, sessionIndex])

  return (
    <AccountRow
      row={accountRowState(meta, editor.state)}
      sessionIndex={sessionIndex}
      title={accountTitle(meta, sessionIndex)}
      subtitle={[
        accountDescription(meta),
        props.accountStatus ===
          ProviderAccountStatus.ProviderAccountStatus_DORMANT && 'inactive',
      ]
        .filter(Boolean)
        .join(' · ')}
      editor={editor}
      onSelect={handleSelect}
    />
  )
}

// DeletingSessionCard renders a session of an account whose delete has
// started. It offers no open: the next startup finishes the delete and the
// row goes.
function DeletingSessionCard(props: { session: SessionListEntry }) {
  const sessionIndex = props.session.sessionIndex ?? 0
  const meta = useSessionMetadata(props.session.sessionIndex ?? null)
  return (
    <LauncherRow
      icon={LuUser}
      data-testid="session-card-deleting"
      data-session-index={sessionIndex || ''}
      trailing={
        <span className="bg-foreground/6 text-foreground-alt/75 micro-ten rounded-full px-1.5 py-0.5 font-medium">
          Deleting
        </span>
      }
    >
      <LauncherRowText title={accountTitle(meta, sessionIndex)} />
    </LauncherRow>
  )
}
