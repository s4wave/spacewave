import type { ChatRoomListView, ChatRoomRow } from './room-list-state.js'

// badgeCount shows a count up to 99, and 99+ above it or when the count
// covers history not yet read.
export function badgeCount(count: number, exact: boolean): string {
  if (count > 99) return '99+'
  return exact ? String(count) : `${count}+`
}

// roomListSummary sums up the unread rooms and mentions in the header.
export function roomListSummary(view: ChatRoomListView): string {
  if (view.status === 'loading') return 'Loading rooms'
  if (view.status === 'empty') return 'No rooms'
  const parts: string[] = []
  if (view.mentionCount > 0) {
    parts.push(plural(view.mentionCount, 'mention'))
  }
  if (view.unreadRooms > 0) {
    parts.push(`${plural(view.unreadRooms, 'room')} unread`)
  }
  return parts.length ? parts.join(' · ') : 'All caught up'
}

// roomRowLabel names a row for a screen reader: the room, its Space and its
// unread and mention counts.
export function roomRowLabel(row: ChatRoomRow): string {
  const parts = [`${row.name} in ${row.spaceName}`]
  if (row.status === 'failed') parts.push("couldn't load")
  if (row.unreadCount > 0) {
    parts.push(
      `${badgeCount(row.unreadCount, row.unreadExact)} unread ${row.unreadCount === 1 && row.unreadExact ? 'message' : 'messages'}`,
    )
  }
  if (row.mentionCount > 0) parts.push(plural(row.mentionCount, 'mention'))
  return parts.join(', ')
}

// plural counts a noun, adding s for any count but one.
function plural(count: number, noun: string): string {
  return `${count} ${noun}${count === 1 ? '' : 's'}`
}
