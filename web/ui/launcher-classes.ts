// launcherRowClass lays out a launcher row: tile, text, then any trailing
// controls. A row holding a LauncherRowButton highlights on hover and shows
// the button's keyboard focus on the whole row.
export const launcherRowClass =
  'text-foreground-alt relative mx-2 flex items-center gap-3 rounded-lg px-3 py-1.5 transition-colors duration-200 has-[[data-row-select]:enabled]:hover:bg-foreground/5 has-[[data-row-select]:focus-visible]:bg-foreground/5 has-[[data-row-select]:focus-visible]:ring-2 has-[[data-row-select]:focus-visible]:ring-ring/50 has-[[data-row-select]:disabled]:opacity-50'
