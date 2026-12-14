import { describe, expect, it, vi } from 'vitest'

import { ChatRoomListStore } from './room-list-store.js'

describe('ChatRoomListStore', () => {
  it('notifies subscribers on a change and skips a dropped report', () => {
    const store = new ChatRoomListStore()
    const listener = vi.fn()
    const unsubscribe = store.subscribe(listener)

    // A report for a Space the list doesn't hold changes nothing.
    const before = store.getSnapshot()
    store.dispatch({ type: 'space', spaceId: 'gone', status: 'loading' })
    expect(store.getSnapshot()).toBe(before)
    expect(listener).not.toHaveBeenCalled()

    // Listing the Spaces changes the state and notifies.
    store.dispatch({ type: 'spaces', spaces: [{ id: 's1', name: 'Aperture' }] })
    expect(listener).toHaveBeenCalledTimes(1)
    expect(Object.keys(store.getSnapshot().spaces)).toEqual(['s1'])

    // An unsubscribed listener hears nothing more.
    unsubscribe()
    store.dispatch({ type: 'spaces', spaces: [] })
    expect(listener).toHaveBeenCalledTimes(1)
  })
})
