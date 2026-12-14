// The "keep a full copy" switch for this Device, as KeepFullCopy.tla draws
// it: the stored setting, the switch's write, and the value the last press
// asked for.

// KeepFullCopyWrite is the switch's write: idle, saving, or failed.
export type KeepFullCopyWrite = 'idle' | 'saving' | 'failed'

// KeepFullCopyAction is one press the switch offers: turn the copy on, turn
// it off, or retry the failed write.
export type KeepFullCopyAction = 'keepOn' | 'keepOff' | 'retry'

// KeepFullCopyState is the switch's state: keep is the stored setting, sw
// the switch's write, and target the value the last press asked for.
export interface KeepFullCopyState {
  keep: boolean
  sw: KeepFullCopyWrite
  target: boolean
}

// keepFullCopyIdle is the switch at rest on the stored setting keep.
export function keepFullCopyIdle(keep: boolean): KeepFullCopyState {
  return { keep, sw: 'idle', target: keep }
}

// shownKeepFullCopy lists the presses the switch offers: none while its write
// is saving, otherwise the one that flips the stored value, and Retry after a
// failed write. A failed write still shows the stored value.
export function shownKeepFullCopy(s: KeepFullCopyState): KeepFullCopyAction[] {
  if (s.sw === 'saving') return []
  const flip: KeepFullCopyAction = s.keep ? 'keepOff' : 'keepOn'
  return s.sw === 'failed' ? [flip, 'retry'] : [flip]
}

// keepFullCopyHint is the switch's words for its state.
export function keepFullCopyHint(s: KeepFullCopyState): string {
  if (s.sw === 'saving') return s.target ? 'Turning on' : 'Turning off'
  if (s.sw === 'failed') return 'Could not save the setting'
  return s.keep
    ? 'This Device keeps a full copy'
    : 'This Device fetches files when opened'
}

// pressKeepFullCopy starts the write a shown press asks for, or returns null
// when the switch does not offer it. The switch saves the requested value;
// Retry saves the value the failed write asked for.
export function pressKeepFullCopy(
  s: KeepFullCopyState,
  action: KeepFullCopyAction,
): KeepFullCopyState | null {
  if (!shownKeepFullCopy(s).includes(action)) return null
  if (action === 'retry') return { ...s, sw: 'saving' }
  return { ...s, sw: 'saving', target: action === 'keepOn' }
}

// savedKeepFullCopy lands a saving write: the stored value becomes the one
// it asked for, even after another session's write.
export function savedKeepFullCopy(s: KeepFullCopyState): KeepFullCopyState {
  if (s.sw !== 'saving') return s
  return { ...s, sw: 'idle', keep: s.target }
}

// failedKeepFullCopy fails a saving write, keeping the stored value.
export function failedKeepFullCopy(s: KeepFullCopyState): KeepFullCopyState {
  if (s.sw !== 'saving') return s
  return { ...s, sw: 'failed' }
}

// KeepFullCopyEligibility is what decides whether this Device's switch
// applies to a Space's linked folder.
export interface KeepFullCopyEligibility {
  // providerId is the session's provider: only a local account keeps
  // account replica copies on this Device.
  providerId: string
  // linker is set on the Device that links the folder, which already holds
  // every chunk.
  linker: boolean
  // source is how the account acquired the Space, from its list entry, or
  // undefined while the list loads or lacks the Space.
  source: string | undefined
}

// keepFullCopyApplies reports whether the switch changes what this Device
// copies of the Space: the session's local account replicates the Space,
// which it does for the Spaces it did not join by invitation (Go's
// provider_local.ReplicatesSpace), and this Device does not link the folder.
export function keepFullCopyApplies(e: KeepFullCopyEligibility): boolean {
  if (e.providerId !== 'local' || e.linker) return false
  return e.source !== undefined && e.source !== 'shared'
}
