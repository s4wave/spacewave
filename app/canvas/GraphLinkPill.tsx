import {
  LuEye,
  LuEyeOff,
  LuLocateFixed,
  LuPlus,
  LuTrash2,
} from 'react-icons/lu'

import { predicateLabel } from '@s4wave/web/object/relations/relations.js'
import { cn } from '@s4wave/web/style/utils.js'

import type { EphemeralEdge } from './types.js'

interface GraphLinkPillProps {
  edge: EphemeralEdge
  loaded: boolean
  // onPrimary focuses or loads the linked object. When onPrimary is absent,
  // the pill only labels the link.
  onPrimary?: () => void
  onHide?: () => void
  onDelete?: () => void
}

interface GraphLinkBadgesProps {
  edge: EphemeralEdge
}

/** GraphLinkBadges flags a link as protected or capped. */
function GraphLinkBadges({ edge }: GraphLinkBadgesProps) {
  const capped =
    (edge.direction === 'out' && edge.outgoingTruncated) ||
    (edge.direction === 'in' && edge.incomingTruncated)

  return (
    <>
      {edge.protected && (
        <span className="border-foreground/8 bg-foreground/5 text-foreground-alt/60 rounded px-1 py-0.5">
          protected
        </span>
      )}
      {capped && (
        <span className="border-warning/20 bg-warning/10 text-warning rounded px-1 py-0.5">
          capped
        </span>
      )}
    </>
  )
}

// GraphLinkPill renders the inline Canvas graph-link action pill.
export function GraphLinkPill({
  edge,
  loaded,
  onPrimary,
  onHide,
  onDelete,
}: GraphLinkPillProps) {
  const hide = edge.hideable && onHide
  const remove = edge.userRemovable && onDelete
  const label = predicateLabel(edge.predicate)
  return (
    <div data-canvas-link className="flex h-6.5 max-w-64 items-center">
      <button
        type="button"
        className={cn(
          'bg-background-card/50 text-foreground border-foreground/10 hover:border-foreground/20 flex h-6.5 min-w-0 items-center gap-1 rounded-l-md border px-1.5 py-0.5 micro-text shadow-lg backdrop-blur-sm transition-colors',
          hide || remove ? 'border-r-0' : 'rounded-r-md',
        )}
        onClick={onPrimary}
        disabled={!onPrimary}
        title={
          onPrimary
            ? `${loaded ? 'Focus' : 'Load'} ${edge.linkedObjectLabel}`
            : edge.linkedObjectLabel
        }
      >
        <span className="text-brand/70 font-medium">{label}</span>
        <span className="text-foreground-alt/30">/</span>
        <span className="max-w-24 truncate font-medium">
          {edge.linkedObjectLabel}
        </span>
        {edge.linkedObjectTypeLabel && (
          <span className="text-foreground-alt/60 max-w-20 truncate">
            {edge.linkedObjectTypeLabel}
          </span>
        )}
        <GraphLinkBadges edge={edge} />
        {onPrimary && (
          <span className="ml-auto flex items-center gap-1">
            {loaded ? (
              <LuLocateFixed className="size-3" />
            ) : (
              <LuPlus className="size-3" />
            )}
            {loaded ? 'Focus' : 'Load'}
          </span>
        )}
      </button>
      {hide && (
        <button
          type="button"
          className={cn(
            'bg-background-card/50 text-foreground border-foreground/10 hover:border-foreground/20 flex h-6.5 items-center border px-1 py-0.5 shadow-lg backdrop-blur-sm transition-colors',
            remove ? 'border-r-0' : 'rounded-r-md',
          )}
          onClick={onHide}
          title={`Hide ${label} link`}
        >
          <LuEyeOff className="size-3" />
        </button>
      )}
      {remove && (
        <button
          type="button"
          className="bg-background-card/50 text-destructive border-foreground/10 hover:border-destructive/20 hover:bg-destructive/10 flex h-6.5 items-center rounded-r-md border px-1 py-0.5 shadow-lg backdrop-blur-sm transition-colors"
          onClick={onDelete}
          title={`Delete ${label} link`}
        >
          <LuTrash2 className="size-3" />
        </button>
      )}
    </div>
  )
}

interface HiddenGraphLinksButtonProps {
  count: number
  onShow: () => void
}

// HiddenGraphLinksButton shows a selected node's hidden links again.
export function HiddenGraphLinksButton({
  count,
  onShow,
}: HiddenGraphLinksButtonProps) {
  return (
    <button
      type="button"
      data-canvas-link
      className="bg-background-card/50 text-foreground-alt border-foreground/10 hover:border-foreground/20 hover:text-foreground micro-text flex h-6.5 items-center gap-1 rounded-md border px-1.5 py-0.5 shadow-lg backdrop-blur-sm transition-colors"
      onClick={onShow}
    >
      <LuEye className="size-3" />
      Show {count} hidden
    </button>
  )
}
