// The Setup view's field and press classes, shared by its sections.

/** fieldClass draws a text field or select at the viewer press height. */
export const fieldClass =
  'focus-ring border-foreground/10 h-viewer-press rounded border bg-transparent px-2 text-xs disabled:opacity-50'

/** pressClass draws a bordered text press. */
export const pressClass =
  'focus-ring hover:bg-foreground/5 inline-flex h-viewer-press items-center gap-1 rounded border border-foreground/10 px-2 text-xs disabled:opacity-40 [&_svg]:size-3.5'

/** iconPressClass draws an icon press. */
export const iconPressClass =
  'focus-ring hover:bg-foreground/5 inline-flex size-viewer-press items-center justify-center rounded disabled:opacity-30 [&_svg]:size-3.5'
