import type { ChatRoomSummary } from '@s4wave/sdk/chat/room-summary.js'

import { channelTitle, chatFailure } from './chat-copy.js'

// ChatRoomLoad is how far a Space's or a room's read has come.
export type ChatRoomLoad = 'loading' | 'ready' | 'failed'

// ChatRoomSpaceRef names a Space the session lists.
export interface ChatRoomSpaceRef {
  id: string
  name: string
  orgId?: string
}

// ChatRoomSpace is a listed Space and the read of its channels.
export interface ChatRoomSpace extends ChatRoomSpaceRef {
  status: ChatRoomLoad
  error?: string
  retry?: () => void
  // channelKeys are the Space's channel object keys, unset until listed.
  channelKeys?: readonly string[]
}

// ChatRoom is one channel of a Space with the summary its row shows.
export interface ChatRoom {
  id: string
  spaceId: string
  channelKey: string
  name?: string
  topic?: string
  status: ChatRoomLoad
  error?: string
  retry?: () => void
  // summary is the latest summary read, kept while a newer one loads.
  summary: ChatRoomSummary | null
}

// ChatRoomListState holds every listed Space and room.
export interface ChatRoomListState {
  // spacesListed reports that the session's Space list arrived.
  spacesListed: boolean
  spaces: Readonly<Record<string, ChatRoomSpace>>
  rooms: Readonly<Record<string, ChatRoom>>
}

// ChatRoomListAction changes the room list state.
export type ChatRoomListAction =
  | { type: 'spaces'; spaces: readonly ChatRoomSpaceRef[] | null }
  | {
      type: 'space'
      spaceId: string
      status: ChatRoomLoad
      error?: unknown
      retry?: () => void
      channelKeys?: readonly string[]
    }
  | {
      type: 'room'
      spaceId: string
      channelKey: string
      status: ChatRoomLoad
      error?: unknown
      retry?: () => void
      name?: string
      topic?: string
      summary?: ChatRoomSummary | null
    }

// initialChatRoomListState is the state before the Space list arrives.
export const initialChatRoomListState: ChatRoomListState = {
  spacesListed: false,
  spaces: {},
  rooms: {},
}

// chatRoomId identifies a room by its Space and channel object key.
export function chatRoomId(spaceId: string, channelKey: string): string {
  return `${spaceId}/-/${channelKey}`
}

// chatRoomPath is the session-relative path that opens a room's channel.
export function chatRoomPath(room: {
  spaceId: string
  channelKey: string
  orgId?: string
}): string {
  const space = `so/${room.spaceId}/-/${room.channelKey}`
  return room.orgId ? `org/${room.orgId}/${space}` : space
}

// chatRoomListReducer applies one Space list, Space or room report. A report
// for a Space or room no longer listed is dropped, so a late report from an
// unmounting source can't bring it back.
export function chatRoomListReducer(
  state: ChatRoomListState,
  action: ChatRoomListAction,
): ChatRoomListState {
  switch (action.type) {
    case 'spaces':
      return applySpaces(state, action.spaces)
    case 'space':
      return applySpace(state, action)
    case 'room':
      return applyRoom(state, action)
  }
}

// applySpaces replaces the listed Spaces, keeping each remaining Space's read
// and dropping the rooms of the Spaces that left.
function applySpaces(
  state: ChatRoomListState,
  refs: readonly ChatRoomSpaceRef[] | null,
): ChatRoomListState {
  if (!refs) return { ...state, spacesListed: false }
  const spaces: Record<string, ChatRoomSpace> = {}
  for (const ref of refs) {
    const prev = state.spaces[ref.id]
    spaces[ref.id] = prev
      ? { ...prev, name: ref.name, orgId: ref.orgId }
      : { ...ref, status: 'loading' }
  }
  const rooms = Object.fromEntries(
    Object.entries(state.rooms).filter(([, room]) => room.spaceId in spaces),
  )
  return { spacesListed: true, spaces, rooms }
}

// applySpace records a Space's read and, with its channel keys, drops the
// rooms that are no longer channels of it.
function applySpace(
  state: ChatRoomListState,
  action: Extract<ChatRoomListAction, { type: 'space' }>,
): ChatRoomListState {
  const prev = state.spaces[action.spaceId]
  if (!prev) return state
  const channelKeys = action.channelKeys ?? prev.channelKeys
  const space: ChatRoomSpace = {
    ...prev,
    status: action.status,
    error:
      action.status === 'failed'
        ? chatFailure(`Couldn't read the rooms in ${prev.name}`, action.error)
        : undefined,
    retry: action.retry,
    channelKeys,
  }
  let rooms = state.rooms
  if (action.channelKeys) {
    const keep = new Set(action.channelKeys)
    rooms = Object.fromEntries(
      Object.entries(state.rooms).filter(
        ([, room]) =>
          room.spaceId !== action.spaceId || keep.has(room.channelKey),
      ),
    )
  }
  return {
    ...state,
    spaces: { ...state.spaces, [action.spaceId]: space },
    rooms,
  }
}

// applyRoom records a room's read, keeping its last name, topic and summary
// while a newer read loads.
function applyRoom(
  state: ChatRoomListState,
  action: Extract<ChatRoomListAction, { type: 'room' }>,
): ChatRoomListState {
  const space = state.spaces[action.spaceId]
  if (!space?.channelKeys?.includes(action.channelKey)) return state
  const id = chatRoomId(action.spaceId, action.channelKey)
  const prev = state.rooms[id]
  const room: ChatRoom = {
    id,
    spaceId: action.spaceId,
    channelKey: action.channelKey,
    name: action.name ?? prev?.name,
    topic: action.topic ?? prev?.topic,
    status: action.status,
    error:
      action.status === 'failed'
        ? chatFailure("Couldn't read this room", action.error)
        : undefined,
    retry: action.retry,
    summary: action.summary ?? prev?.summary ?? null,
  }
  return { ...state, rooms: { ...state.rooms, [id]: room } }
}

// ChatRoomRow is a room as its list row shows it.
export interface ChatRoomRow {
  id: string
  spaceId: string
  spaceName: string
  orgId?: string
  channelKey: string
  name: string
  topic: string
  status: ChatRoomLoad
  error?: string
  retry?: () => void
  unreadCount: number
  mentionCount: number
  // unreadExact is false when the count includes history not yet read.
  unreadExact: boolean
  lastMessage: ChatRoomSummary['lastMessage']
  lastActivityAt: Date | null
}

// ChatRoomListView is what the room list draws.
export interface ChatRoomListView {
  // status is loading until a room or every Space has arrived, then empty
  // or ready.
  status: 'loading' | 'empty' | 'ready'
  rows: ChatRoomRow[]
  failedSpaces: ChatRoomSpace[]
  unreadRooms: number
  mentionCount: number
}

// compareChatRoomRows orders rooms with mentions first, then unread rooms,
// then by latest activity, then by Space and room name.
export function compareChatRoomRows(a: ChatRoomRow, b: ChatRoomRow): number {
  return (
    Number(b.mentionCount > 0) - Number(a.mentionCount > 0) ||
    Number(b.unreadCount > 0) - Number(a.unreadCount > 0) ||
    (b.lastActivityAt?.getTime() ?? 0) - (a.lastActivityAt?.getTime() ?? 0) ||
    a.spaceName.localeCompare(b.spaceName) ||
    a.name.localeCompare(b.name) ||
    compareStrings(a.id, b.id)
  )
}

// selectChatRoomList derives the sorted rows and the list status.
export function selectChatRoomList(state: ChatRoomListState): ChatRoomListView {
  const rows: ChatRoomRow[] = []
  for (const room of Object.values(state.rooms)) {
    const space = state.spaces[room.spaceId]
    if (!space) continue
    rows.push({
      id: room.id,
      spaceId: room.spaceId,
      spaceName: space.name,
      orgId: space.orgId,
      channelKey: room.channelKey,
      name: channelTitle(room.name),
      topic: room.topic ?? '',
      status: room.status,
      error: room.error,
      retry: room.retry,
      unreadCount: room.summary?.unreadCount ?? 0,
      mentionCount: room.summary?.mentionCount ?? 0,
      unreadExact: room.summary?.exact ?? true,
      lastMessage: room.summary?.lastMessage ?? null,
      lastActivityAt: room.summary?.lastActivityAt ?? null,
    })
  }
  rows.sort(compareChatRoomRows)

  const spaces = Object.values(state.spaces)
  const failedSpaces = spaces
    .filter((space) => space.status === 'failed')
    .sort((a, b) => a.name.localeCompare(b.name))
  const spacesLoading =
    !state.spacesListed || spaces.some((space) => space.status === 'loading')
  let status: ChatRoomListView['status'] = 'ready'
  if (rows.length === 0) status = spacesLoading ? 'loading' : 'empty'

  return {
    status,
    rows,
    failedSpaces,
    unreadRooms: rows.filter((row) => row.unreadCount > 0).length,
    mentionCount: rows.reduce((sum, row) => sum + row.mentionCount, 0),
  }
}

// compareStrings orders two strings by code unit, independent of locale.
function compareStrings(a: string, b: string): number {
  if (a < b) return -1
  return a > b ? 1 : 0
}

// chatRoomSpaces names the Spaces of the session's Space list, null while
// the list loads.
export function chatRoomSpaces(
  list:
    | ReadonlyArray<{
        entry?: { ref?: { providerResourceRef?: { id?: string } } }
        spaceMeta?: { name?: string }
      }>
    | null
    | undefined,
): ChatRoomSpaceRef[] | null {
  if (!list) return null
  return list.flatMap((item) => {
    const id = item.entry?.ref?.providerResourceRef?.id
    return id ? [{ id, name: item.spaceMeta?.name || 'Untitled' }] : []
  })
}
