import { useAppEnvironment } from '@s4wave/web/sdk/app/environment.js'
import { useCallback, useEffect, useMemo, useState } from 'react'

import { type To } from '@s4wave/web/router/router.js'
import {
  resolvePath,
  useNavigate,
  useParams,
  usePath,
} from '@s4wave/web/router/router-context.js'
import { LoadingCard } from '@s4wave/web/ui/loading/LoadingCard.js'
import { useRootResource } from '@s4wave/web/hooks/useRootResource.js'
import { markInteracted } from '@s4wave/web/state/interaction.js'
import {
  SessionIndexContext,
  SessionRouteContext,
} from '@s4wave/web/contexts/resource-contexts.js'
import { useSessionList } from '@s4wave/app/hooks/useSessionList.js'
import { useSessionMetadata } from '@s4wave/app/hooks/useSessionMetadata.js'
import { SessionContainer } from './session/SessionContainer.js'
import { PinUnlockOverlay } from './session/PinUnlockOverlay.js'
import {
  SessionLockMode,
  type EntityCredential,
  type SessionMetadata,
} from '@s4wave/core/session/session.pb.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { Root } from '@s4wave/sdk/root/root.js'
import type { WatchSessionsResponse } from '@s4wave/sdk/root/root.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { useSessionMount } from './hooks/useSharedMounts.js'

// useSessionAttachmentVersion changes only when an established Session moves
// between provider accounts. Initial metadata hydration describes the Session
// already being mounted and must not restart that mount.
function useSessionAttachmentVersion(
  sessionIdx: number | null,
  attachmentKey: string | null,
  deferRefresh: boolean,
): number {
  const [state, setState] = useState<{
    sessionIdx: number | null
    key: string | null
    refreshPending: boolean
    version: number
  }>({
    sessionIdx,
    key: attachmentKey,
    refreshPending: false,
    version: 0,
  })

  if (state.sessionIdx !== sessionIdx) {
    setState({
      sessionIdx,
      key: attachmentKey,
      refreshPending: false,
      version: state.version,
    })
  } else if (attachmentKey !== null && state.key === null) {
    setState({ ...state, key: attachmentKey })
  } else if (attachmentKey !== null && state.key !== attachmentKey) {
    if (deferRefresh) {
      setState({ ...state, key: attachmentKey, refreshPending: true })
    } else {
      setState({
        ...state,
        key: attachmentKey,
        refreshPending: false,
        version: state.version + 1,
      })
    }
  } else if (!deferRefresh && state.refreshPending) {
    setState({
      ...state,
      refreshPending: false,
      version: state.version + 1,
    })
  }

  return state.version
}

// sessionListPresence reports whether the loaded session list contains
// sessionIdx, or null while the list is loading, errored, or unrelated to a
// mounted session.
function sessionListPresence(
  sessionIdx: number | null,
  rootResource: Resource<Root>,
  sessionList: Resource<WatchSessionsResponse>,
): boolean | null {
  if (
    !sessionIdx ||
    !rootResource.value ||
    sessionList.loading ||
    sessionList.error ||
    !sessionList.value
  ) {
    return null
  }
  const sessions = sessionList.value.sessions ?? []
  return sessions.some((entry) => entry.sessionIndex === sessionIdx)
}

// useLeaveMissingSession navigates back to / when the session index does not
// exist or disappears from the watched session list (e.g. deleted from another
// tab or client). A session disappears only after the list has shown it: a
// session created just before its route opens can reach the route before the
// watched list delivers it, and that older list must not send the user away.
function useLeaveMissingSession(
  rootResource: Resource<Root>,
  sessionIdx: number | null,
  sessionResource: Resource<Session>,
): void {
  const navigate = useNavigate()
  const sessionList = useSessionList()
  const sessionMissing =
    !!sessionIdx &&
    !!rootResource.value &&
    !sessionResource.loading &&
    !sessionResource.error &&
    !sessionResource.value
  const presence = sessionListPresence(sessionIdx, rootResource, sessionList)
  const [listedIdx, setListedIdx] = useState<number | null>(null)
  if (presence === true && listedIdx !== sessionIdx) {
    setListedIdx(sessionIdx)
  }
  const sessionDeleted = presence === false && listedIdx === sessionIdx
  const shouldLeave = sessionMissing || sessionDeleted
  useEffect(() => {
    if (!shouldLeave) return
    console.warn(
      sessionDeleted
        ? 'session idx removed from session list, redirecting to /'
        : 'session idx returned not found, redirecting to /',
      sessionIdx,
    )
    navigate({ path: '/', replace: true })
  }, [navigate, sessionDeleted, sessionIdx, shouldLeave])
}

// useAttachedSession mounts the Session at sessionIdx and leaves an index
// that does not exist or is removed while mounted.
//
// Always try to mount. If the session is already unlocked (or auto-unlock),
// mount succeeds immediately. If PIN-locked, mount blocks until unlock.
// Tabs on the same Session share the mount. A tab that saw the Session move
// to another account remounts it once under the new attachment.
function useAttachedSession(
  rootResource: Resource<Root>,
  sessionIdx: number | null,
  metadata: SessionMetadata | null,
  path: string,
): Resource<Session> {
  // Pairing keeps its original Session until the user leaves the flow so its
  // approval and completion remain available through an account transition.
  const isPairing = /\/(?:pair|setup\/link-device)(?:\/|$)/.test(path)
  const attachmentKey =
    metadata?.providerId && metadata.providerAccountId
      ? `${metadata.providerId}/${metadata.providerAccountId}`
      : null
  const attachmentVersion = useSessionAttachmentVersion(
    sessionIdx,
    attachmentKey,
    isPairing,
  )

  // Mount the Session, under the new account once it moves.
  const environment = useAppEnvironment()
  const sessionResource = useSessionMount(rootResource, sessionIdx, {
    generation: attachmentVersion > 0 ? (attachmentKey ?? '') : '',
    onSuccess: () => {
      markInteracted(environment.storage)
    },
  })

  useLeaveMissingSession(rootResource, sessionIdx, sessionResource)

  return sessionResource
}

// AppSession handles the /u/{session-idx}/* path.
export function AppSession() {
  const navigate = useNavigate()
  const { sessionIndex: sessionIndexParam } = useParams()

  const sessionIdx = parseInt(sessionIndexParam ?? '') || null
  const sessionBasePath = sessionIdx ? `/u/${sessionIdx}` : '/u'

  const rootResource = useRootResource()
  const metadata = useSessionMetadata(sessionIdx)
  const path = usePath()

  const isPinLocked = metadata?.lockMode === SessionLockMode.PIN_ENCRYPTED

  const handleUnlock = useCallback(
    async (pin: Uint8Array) => {
      const root = rootResource.value
      if (!root || !sessionIdx) return
      await root.unlockSession(sessionIdx, pin)
    },
    [rootResource.value, sessionIdx],
  )

  const sessionResource = useAttachedSession(
    rootResource,
    sessionIdx,
    metadata,
    path,
  )

  const handleReset = useCallback(
    async (idx: number, credential: EntityCredential) => {
      const root = rootResource.value
      if (!root) return
      await root.resetSession(idx, credential)
    },
    [rootResource.value],
  )

  const sessionNavigate = useCallback(
    (to: To) => {
      navigate({
        ...to,
        path: resolvePath(sessionBasePath, to),
      })
    },
    [navigate, sessionBasePath],
  )

  const sessionRoute = useMemo(
    () => ({
      basePath: sessionBasePath,
      navigate: sessionNavigate,
    }),
    [sessionBasePath, sessionNavigate],
  )

  if (!sessionIdx) {
    console.warn('session idx invalid, redirecting to /', sessionIdx)
    queueMicrotask(() => navigate({ path: '/', replace: true }))
    return null
  }

  // Wrap all session-level renders in SessionIndexContext so children
  // can access the session index without parsing the URL.
  // A remount keeps the previous value while loading. The mount of a
  // PIN-locked session blocks until unlock, so treat any pending mount as
  // locked, matching the initial mount where the value is still null.
  let content: React.ReactNode
  if (
    isPinLocked &&
    metadata &&
    (sessionResource.loading || !sessionResource.value)
  ) {
    content = (
      <PinUnlockOverlay
        metadata={metadata}
        onUnlock={handleUnlock}
        onReset={handleReset}
      />
    )
  } else if (sessionResource.error) {
    content = (
      <div className="flex h-full min-h-0 w-full flex-1 items-center justify-center p-6">
        <div className="w-full max-w-sm">
          <LoadingCard
            view={{
              state: 'error',
              title: 'Failed to load session',
              error: sessionResource.error.message,
              onRetry: sessionResource.retry,
            }}
          />
        </div>
      </div>
    )
  } else if (sessionResource.loading || !sessionResource.value) {
    content = (
      <div className="flex h-full min-h-0 w-full flex-1 items-center justify-center p-6">
        <div className="w-full max-w-sm">
          <LoadingCard
            view={{
              state: 'loading',
              title: 'Loading session',
              detail: 'Connecting to the session.',
            }}
          />
        </div>
      </div>
    )
  } else {
    content = (
      <SessionContainer
        sessionResource={sessionResource}
        metadata={metadata ?? undefined}
      />
    )
  }

  return (
    <SessionIndexContext.Provider value={sessionIdx}>
      <SessionRouteContext.Provider value={sessionRoute}>
        {content}
      </SessionRouteContext.Provider>
    </SessionIndexContext.Provider>
  )
}
