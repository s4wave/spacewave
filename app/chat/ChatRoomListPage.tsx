import {
  memo,
  useCallback,
  useEffect,
  useMemo,
  useState,
  useSyncExternalStore,
} from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useResource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import {
  useSharedObjectBodyMount,
  useSharedObjectMount,
  useSpaceMount,
  useSpaceWorldMount,
} from '@s4wave/app/hooks/useSharedMounts.js'
import { useWatchSpacesList } from '@s4wave/app/system/useSystemStatus.js'
import { ChatHandle } from '@s4wave/sdk/chat/chat.js'
import { ChatChannelTypeID } from '@s4wave/sdk/chat/chat_typeid.pb.js'
import { readChatRoomSummary } from '@s4wave/sdk/chat/room-summary.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import {
  SessionContext,
  useSessionNavigate,
} from '@s4wave/web/contexts/resource-contexts.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'

import { ChatRoomList } from './ChatRoomList.js'
import {
  chatRoomPath,
  chatRoomSpaces,
  selectChatRoomList,
  type ChatRoomRow,
  type ChatRoomSpaceRef,
} from './room-list-state.js'
import {
  ChatRoomListStore,
  ChatRoomListStoreContext,
  useChatRoomListDispatch,
} from './room-list-store.js'

// ChatRoomListPage lists the rooms of every Space in the session and opens
// the one the reader selects.
export function ChatRoomListPage() {
  const session = SessionContext.useContext()
  const spacesList = useWatchSpacesList()
  const spaces = useMemo(() => chatRoomSpaces(spacesList), [spacesList])
  const navigateSession = useSessionNavigate()
  const handleSelect = useCallback(
    (row: ChatRoomRow) => navigateSession({ path: chatRoomPath(row) }),
    [navigateSession],
  )
  return (
    <div className="bg-background-primary flex h-full min-h-0 w-full justify-center">
      <div className="sm:border-foreground/8 flex h-full min-h-0 w-full max-w-2xl min-w-0 flex-col sm:border-x">
        <ChatRoomListSources
          session={session}
          spaces={spaces}
          onSelect={handleSelect}
        />
      </div>
    </div>
  )
}

// ChatRoomListSources reads each Space's rooms into a room list store and
// draws the list from its state.
export function ChatRoomListSources({
  session,
  spaces,
  selectedRoomId,
  onSelect,
}: {
  session: Resource<Session>
  spaces: readonly ChatRoomSpaceRef[] | null
  selectedRoomId?: string
  onSelect: (row: ChatRoomRow) => void
}) {
  const [store] = useState(() => new ChatRoomListStore())
  const state = useSyncExternalStore(
    store.subscribe,
    store.getSnapshot,
    store.getSnapshot,
  )
  useEffect(() => {
    store.dispatch({ type: 'spaces', spaces })
  }, [store, spaces])
  const view = useMemo(() => selectChatRoomList(state), [state])

  // Mount a source only for a Space the state already holds: a child's
  // effect runs before this one, and the reducer drops reports for Spaces
  // it doesn't know.
  const spaceIds = useMemo(() => Object.keys(state.spaces), [state.spaces])
  return (
    <ChatRoomListStoreContext value={store}>
      {spaceIds.map((spaceId) => (
        <ChatSpaceRoomsSource
          key={spaceId}
          session={session}
          spaceId={spaceId}
        />
      ))}
      <ChatRoomList
        view={view}
        selectedRoomId={selectedRoomId}
        onSelect={onSelect}
      />
    </ChatRoomListStoreContext>
  )
}

// ChatSpaceRoomsSource mounts one Space's World and reports its channels,
// following the World's revisions, and mounts a source for each channel.
const ChatSpaceRoomsSource = memo(function ChatSpaceRoomsSource({
  session,
  spaceId,
}: {
  session: Resource<Session>
  spaceId: string
}) {
  const dispatch = useChatRoomListDispatch()
  const sharedObject = useSharedObjectMount(session, spaceId)
  const body = useSharedObjectBodyMount(sharedObject)
  const space = useSpaceMount(body)
  const world = useSpaceWorldMount(space)
  const channels = useWorldQuery(
    world,
    (state, signal) => state.listObjectsWithType(ChatChannelTypeID, signal),
    [],
    { equals: sameKeys },
  )

  // A Space the session no longer holds has no rooms.
  const missing = !sharedObject.loading && !sharedObject.value
  const failed = [sharedObject, body, space, world, channels].find(
    (resource) => resource.error,
  )
  const failedError = failed?.error ?? null
  const failedRetry = failed?.retry
  const channelKeys = missing ? noKeys : channels.value
  useEffect(() => {
    if (failedError) {
      dispatch({
        type: 'space',
        spaceId,
        status: 'failed',
        error: failedError,
        retry: failedRetry,
      })
      return
    }
    dispatch(
      channelKeys
        ? { type: 'space', spaceId, status: 'ready', channelKeys }
        : { type: 'space', spaceId, status: 'loading' },
    )
  }, [dispatch, spaceId, failedError, failedRetry, channelKeys])

  return channelKeys?.map((channelKey) => (
    <ChatRoomSource
      key={channelKey}
      world={world}
      spaceId={spaceId}
      channelKey={channelKey}
    />
  ))
})

// ChatRoomSource follows one channel's metadata and read positions, both
// streamed, and re-reads its unread tail when either changes.
export const ChatRoomSource = memo(function ChatRoomSource({
  world,
  spaceId,
  channelKey,
}: {
  world: Resource<IWorldState>
  spaceId: string
  channelKey: string
}) {
  const dispatch = useChatRoomListDispatch()
  const handle = useAccessTypedHandle(
    world,
    channelKey,
    ChatHandle,
    ChatChannelTypeID,
  )
  const info = useStreamingResource(
    handle,
    (chat: ChatHandle, signal: AbortSignal) => chat.watchChannelInfo(signal),
    [],
    { reconnect: true },
  )
  const receipts = useStreamingResource(
    handle,
    (chat: ChatHandle, signal: AbortSignal) => chat.watchReadPositions(signal),
    [],
    { reconnect: true },
  )

  // Read the tail again when a message arrives or a receipt moves.
  const infoLoaded = info.value != null
  const messageCount = info.value?.messageCount ?? 0n
  const receiptsValue = receipts.value
  const summary = useResource(
    handle,
    async (chat: ChatHandle, signal: AbortSignal) => {
      if (!infoLoaded || !receiptsValue) return null
      return await readChatRoomSummary(chat, receiptsValue, signal)
    },
    [infoLoaded, messageCount, receiptsValue],
  )

  // Report the room to the list, a failure first.
  const unavailable = !handle.loading && !handle.error && !handle.value
  const failed = [handle, info, receipts, summary].find(
    (resource) => resource.error,
  )
  const failedError = failed?.error ?? null
  const failedRetry = failed?.retry
  const name = info.value?.name
  const topic = info.value?.topic
  const summaryValue = summary.value
  useEffect(() => {
    if (failedError || unavailable) {
      dispatch({
        type: 'room',
        spaceId,
        channelKey,
        status: 'failed',
        error: failedError ?? new Error("This channel isn't available"),
        retry: failedRetry,
        name,
        topic,
      })
      return
    }
    dispatch({
      type: 'room',
      spaceId,
      channelKey,
      status: summaryValue ? 'ready' : 'loading',
      name,
      topic,
      summary: summaryValue,
    })
  }, [
    dispatch,
    spaceId,
    channelKey,
    failedError,
    failedRetry,
    unavailable,
    name,
    topic,
    summaryValue,
  ])
  return null
})

// noKeys is the channel list of a Space the session doesn't hold.
const noKeys: readonly string[] = []

// sameKeys reports whether two channel key lists match in order.
function sameKeys(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((key, i) => key === b[i])
}
