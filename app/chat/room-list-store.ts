import { createContext, use } from 'react'

import {
  chatRoomListReducer,
  initialChatRoomListState,
  type ChatRoomListAction,
  type ChatRoomListState,
} from './room-list-state.js'

// ChatRoomListStore holds the room list state that the Space and room
// sources report into, for the list to read with useSyncExternalStore.
export class ChatRoomListStore {
  private state: ChatRoomListState = initialChatRoomListState
  private readonly listeners = new Set<() => void>()

  // getSnapshot returns the current room list state.
  readonly getSnapshot = (): ChatRoomListState => this.state

  // subscribe calls the listener after each state change.
  readonly subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener)
    return () => {
      this.listeners.delete(listener)
    }
  }

  // dispatch applies a report to the state and notifies the subscribers
  // when it changed anything.
  readonly dispatch = (action: ChatRoomListAction): void => {
    const next = chatRoomListReducer(this.state, action)
    if (next === this.state) return
    this.state = next
    for (const listener of this.listeners) listener()
  }
}

// ChatRoomListStoreContext carries the store the sources report into.
export const ChatRoomListStoreContext = createContext<ChatRoomListStore | null>(
  null,
)

// useChatRoomListDispatch returns the dispatch of the enclosing room list
// store.
export function useChatRoomListDispatch(): ChatRoomListStore['dispatch'] {
  const store = use(ChatRoomListStoreContext)
  if (!store) throw new Error('ChatRoomListStoreContext is not provided')
  return store.dispatch
}
