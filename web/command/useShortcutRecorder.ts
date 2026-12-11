import { useEffect, useEffectEvent } from 'react'

import {
  heldModifierNames,
  isModifierKey,
  recordedComboFromKeyboardEvent,
} from './key-combo.js'

export interface ShortcutRecording {
  // sequence records several steps until Enter. Otherwise one press ends it.
  sequence: boolean
  // steps are the steps recorded so far.
  steps: readonly string[]
}

export interface ShortcutRecorderOptions {
  // recording is the session in progress, or null when nothing is recorded.
  recording: ShortcutRecording | null
  onHeld: (held: string[]) => void
  onStep: (steps: string[]) => void
  onDone: (steps: string[]) => void
  onCancel: () => void
}

/**
 * useShortcutRecorder owns the keyboard for one recording session.
 *
 * While a session is open every key press is taken before the page sees it,
 * and the document carries data-keybinding-recording so KeyDispatcher runs no
 * command. Esc cancels. A plain shortcut ends on its first key. A key
 * sequence collects steps and ends on Enter once it has two.
 */
export function useShortcutRecorder({
  recording,
  onHeld,
  onStep,
  onDone,
  onCancel,
}: ShortcutRecorderOptions): void {
  const handleKeyDown = useEffectEvent((event: KeyboardEvent) => {
    if (!recording) return
    event.preventDefault()
    event.stopPropagation()
    event.stopImmediatePropagation()
    if (event.key === 'Escape') {
      onCancel()
      return
    }
    if (isModifierKey(event)) {
      onHeld(heldModifierNames(event))
      return
    }
    if (recording.sequence && event.key === 'Enter') {
      if (recording.steps.length > 1) onDone([...recording.steps])
      return
    }
    const combo = recordedComboFromKeyboardEvent(event)
    if (!recording.sequence) {
      onDone([combo])
      return
    }
    onStep([...recording.steps, combo])
  })

  const handleKeyUp = useEffectEvent((event: KeyboardEvent) => {
    if (!recording || !isModifierKey(event)) return
    event.preventDefault()
    event.stopPropagation()
    onHeld(heldModifierNames(event))
  })

  const active = recording !== null
  useEffect(() => {
    if (!active) return
    document.documentElement.dataset.keybindingRecording = 'true'
    document.addEventListener('keydown', handleKeyDown, true)
    document.addEventListener('keyup', handleKeyUp, true)
    return () => {
      delete document.documentElement.dataset.keybindingRecording
      document.removeEventListener('keydown', handleKeyDown, true)
      document.removeEventListener('keyup', handleKeyUp, true)
    }
  }, [active])
}
