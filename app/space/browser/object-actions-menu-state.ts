import { useCallback, useReducer } from 'react'

// MenuAt is where the menu opens and for which object.
interface MenuAt {
  x: number
  y: number
  objectKey: string
}

// MenuState is the menu's step: closed, the list of actions, a confirmation
// of a write, or the rename form. A write in flight is saving, and a failed
// write returns to its step so the person can try again or cancel.
export type MenuState =
  | { step: 'closed' }
  | ({ step: 'actions' } & MenuAt)
  | ({ step: 'delete' | 'index'; saving: boolean } & MenuAt)
  | ({ step: 'rename'; draft: string; saving: boolean } & MenuAt)

// MenuEvent moves the menu.
export type MenuEvent =
  | ({ type: 'open' } & MenuAt)
  | { type: 'close' }
  | { type: 'ask'; step: 'delete' | 'index' | 'rename' }
  | { type: 'edit'; draft: string }
  | { type: 'save' }
  | { type: 'failed' }

// menuReducer moves the menu on an event. Saving finishes by closing the
// menu, or by failed, which keeps the step.
export function menuReducer(state: MenuState, event: MenuEvent): MenuState {
  switch (event.type) {
    case 'open':
      return {
        step: 'actions',
        x: event.x,
        y: event.y,
        objectKey: event.objectKey,
      }
    case 'close':
      return { step: 'closed' }
    case 'ask':
      if (state.step !== 'actions') return state
      return event.step === 'rename'
        ? { ...state, step: 'rename', draft: state.objectKey, saving: false }
        : { ...state, step: event.step, saving: false }
    case 'edit':
      return state.step === 'rename' && !state.saving
        ? { ...state, draft: event.draft }
        : state
    case 'save':
    case 'failed':
      return 'saving' in state
        ? { ...state, saving: event.type === 'save' }
        : state
  }
}

// useObjectActionsMenu keeps the menu's step for one tree.
export function useObjectActionsMenu() {
  const [state, dispatch] = useReducer(menuReducer, { step: 'closed' })
  const open = useCallback(
    (objectKey: string, x: number, y: number) =>
      dispatch({ type: 'open', objectKey, x, y }),
    [],
  )
  return { state, dispatch, open }
}
