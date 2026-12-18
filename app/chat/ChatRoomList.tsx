import { LuAtSign, LuHash, LuMessagesSquare } from 'react-icons/lu'
import { useCallback, type KeyboardEvent } from 'react'

import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { cn } from '@s4wave/web/style/utils.js'
import { Badge } from '@s4wave/web/ui/badge.js'
import { Button } from '@s4wave/web/ui/button.js'
import { nextRow } from '@s4wave/web/ui/sidebar-nav.js'

import { messageBody, messageTime, messageTimeFull } from './chat-copy.js'
import {
  badgeCount,
  roomListSummary,
  roomRowLabel,
} from './room-list-format.js'
import type { ChatRoomListView, ChatRoomRow } from './room-list-state.js'

// ChatRoomListProps are the rooms the list draws and the room selection.
export interface ChatRoomListProps {
  view: ChatRoomListView
  selectedRoomId?: string
  onSelect: (row: ChatRoomRow) => void
}

// ChatRoomList lists the rooms of every Space, unread and mentioned rooms
// first, and opens the room a reader presses, clicks or picks by keyboard.
export function ChatRoomList({
  view,
  selectedRoomId,
  onSelect,
}: ChatRoomListProps) {
  return (
    <nav
      aria-label="Chat rooms"
      className="bg-background-primary flex h-full min-h-0 w-full min-w-0 flex-col overflow-hidden"
    >
      <header className="border-foreground/8 flex shrink-0 items-baseline gap-3 border-b px-3 py-3 sm:px-4">
        <h1 className="text-foreground text-sm font-semibold tracking-tight select-none">
          Rooms
        </h1>
        <p
          role="status"
          className="text-muted-foreground ml-auto min-w-0 truncate text-xs"
        >
          {roomListSummary(view)}
        </p>
      </header>
      {view.failedSpaces.map((space) => (
        <ViewerNotice
          key={space.id}
          testId="chat-room-space-failed"
          tone="warning"
          role="alert"
          actions={
            space.retry ? (
              <Button variant="outline" size="xs" onClick={space.retry}>
                Retry
              </Button>
            ) : undefined
          }
        >
          {space.error}
        </ViewerNotice>
      ))}
      <ChatRoomListBody
        view={view}
        selectedRoomId={selectedRoomId}
        onSelect={onSelect}
      />
    </nav>
  )
}

// ChatRoomListBody draws the rooms, or that they load or that there are none.
function ChatRoomListBody({
  view,
  selectedRoomId,
  onSelect,
}: ChatRoomListProps) {
  // Arrow keys, Home and End move between the rooms' rows.
  const handleKeyDown = useCallback(
    (event: KeyboardEvent<HTMLUListElement>) => {
      const rows = Array.from(
        event.currentTarget.querySelectorAll<HTMLButtonElement>(
          'button[data-room-row]',
        ),
      )
      const current = rows.indexOf(document.activeElement as HTMLButtonElement)
      const next = nextRow(event.key, current, rows.length)
      if (next === null) return
      event.preventDefault()
      rows[next]?.focus()
    },
    [],
  )

  if (view.status === 'loading') {
    return (
      <div className="min-h-0 flex-1">
        <ViewerStatus state="waiting" what="your rooms" />
      </div>
    )
  }
  if (view.status === 'empty') {
    return (
      <div className="mx-auto flex max-w-sm flex-1 flex-col items-center justify-center px-4 py-12 text-center">
        <div className="bg-background-tertiary text-brand mb-4 flex size-11 items-center justify-center rounded-full">
          <LuMessagesSquare className="size-5" aria-hidden="true" />
        </div>
        <h2 className="text-foreground text-sm font-semibold">No rooms yet</h2>
        <p className="text-muted-foreground mt-1.5 text-sm leading-5">
          Rooms appear here once a Space you belong to has a chat channel.
        </p>
      </div>
    )
  }
  return (
    <ul
      aria-label="Rooms"
      onKeyDown={handleKeyDown}
      className="min-h-0 flex-1 overflow-x-hidden overflow-y-auto overscroll-contain py-1"
    >
      {view.rows.map((row) => (
        <li key={row.id}>
          <ChatRoomListRow
            row={row}
            selected={row.id === selectedRoomId}
            onSelect={onSelect}
          />
        </li>
      ))}
    </ul>
  )
}

// ChatRoomListRow is one room: its name, Space, latest message and badges.
function ChatRoomListRow({
  row,
  selected,
  onSelect,
}: {
  row: ChatRoomRow
  selected: boolean
  onSelect: (row: ChatRoomRow) => void
}) {
  const handleClick = useCallback(() => onSelect(row), [onSelect, row])
  const unread = row.unreadCount > 0
  return (
    <button
      type="button"
      data-room-row=""
      aria-label={roomRowLabel(row)}
      aria-current={selected ? 'page' : undefined}
      onClick={handleClick}
      className={cn(
        'flex min-h-14 w-full min-w-0 items-center gap-3 px-3 py-2 text-left sm:px-4',
        'hover:bg-foreground/5 focus-visible:ring-ring focus-visible:bg-foreground/5 outline-none focus-visible:ring-2 focus-visible:ring-inset',
        selected && 'bg-foreground/8',
      )}
    >
      <span
        aria-hidden="true"
        className={cn(
          'bg-background-tertiary flex size-8 shrink-0 items-center justify-center rounded-full',
          unread ? 'text-brand' : 'text-foreground-alt',
        )}
      >
        <LuHash className="size-4" />
      </span>
      <span className="flex min-w-0 flex-1 flex-col gap-0.5">
        <span className="flex min-w-0 items-baseline gap-2">
          <span
            className={cn(
              'min-w-0 truncate text-sm',
              unread
                ? 'text-foreground font-semibold'
                : 'text-foreground-alt font-medium',
            )}
          >
            {row.name}
          </span>
          <span className="text-muted-foreground min-w-0 shrink truncate text-xs">
            {row.spaceName}
          </span>
          {row.lastActivityAt ? (
            <time
              className="text-muted-foreground ml-auto shrink-0 text-xs"
              dateTime={row.lastActivityAt.toISOString()}
              title={messageTimeFull(row.lastActivityAt)}
            >
              {messageTime(row.lastActivityAt)}
            </time>
          ) : null}
        </span>
        <span
          className={cn(
            'min-w-0 truncate text-xs',
            row.status === 'failed'
              ? 'text-destructive'
              : 'text-muted-foreground',
          )}
        >
          {roomRowPreview(row)}
        </span>
      </span>
      {row.mentionCount > 0 || unread ? (
        <span aria-hidden="true" className="flex shrink-0 items-center gap-1">
          {row.mentionCount > 0 ? (
            <Badge variant="brand" data-testid="chat-room-mentions">
              <LuAtSign />
              {badgeCount(row.mentionCount, true)}
            </Badge>
          ) : null}
          {unread ? (
            <Badge
              variant={row.mentionCount > 0 ? 'muted' : 'brand'}
              data-testid="chat-room-unread"
            >
              {badgeCount(row.unreadCount, row.unreadExact)}
            </Badge>
          ) : null}
        </span>
      ) : null}
    </button>
  )
}

// roomRowPreview is the line under a room's name: why it didn't load, its
// latest message, or that it has none.
function roomRowPreview(row: ChatRoomRow): string {
  if (row.status === 'failed') return row.error ?? "Couldn't load this room"
  if (row.lastMessage) return messageBody(row.lastMessage).text
  if (row.status === 'loading') return 'Loading…'
  return row.topic || 'No messages yet'
}
