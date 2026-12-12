// ViewerMedia is what the stage's content is doing: "still" for an image, a
// PDF page or a paused video, "moving" for a video that plays, and "failed"
// once the media could not load.
export type ViewerMedia = 'still' | 'moving' | 'failed'

// FloatState is the part of ViewerFloat.tla the stage holds. media comes from
// the viewer.
export interface FloatState {
  // active is true while the pointer moved or a key went down within the
  // idle window.
  active: boolean
  // focusInside is true while focus is in one of the stage's floats.
  focusInside: boolean
}

// floatsVisible is Visible in ViewerFloat.tla: the floats leave only over
// moving content that nobody touched lately, with focus elsewhere.
export function floatsVisible(media: ViewerMedia, state: FloatState): boolean {
  return media !== 'moving' || state.active || state.focusInside
}

// viewerFloatCardClass is a float's nearly opaque card, which keeps its text
// readable over any media. A status line over the stage uses it too.
export const viewerFloatCardClass =
  'border-foreground/10 bg-background/94 text-foreground absolute z-20 rounded-md border shadow-md select-none'

// viewerFloatPressClass sizes a press in a float: 24px, and a 44px target
// under a coarse pointer. A link styled as a press uses it too.
export const viewerFloatPressClass =
  'focus-ring hover:bg-foreground/8 aria-pressed:bg-foreground/12 h-viewer-press flex shrink-0 items-center justify-center gap-1 rounded px-2 text-xs whitespace-nowrap transition-colors disabled:pointer-events-none disabled:opacity-50 [&_svg]:size-3.5 pointer-coarse:min-h-11'
