import { isValidElement, type ReactNode } from 'react'
import { LuFolderOpen, LuPlus } from 'react-icons/lu'
import { cn } from '@s4wave/web/style/utils.js'
import { Button } from './button.js'

/** EmptyStateAction describes a button configuration for EmptyState. */
export interface EmptyStateAction {
  label: string
  onClick?: () => void
  onPress?: () => void
}

/** EmptyStateProps configures the placeholder for empty lists or panels. */
export interface EmptyStateProps {
  icon?: ReactNode
  motif?: ReactNode
  title: string
  description?: ReactNode
  note?: ReactNode
  action?: EmptyStateAction | ReactNode
  className?: string
  variant?: 'default' | 'compact' | 'panel'
  compact?: boolean
}

// isEmptyStateAction distinguishes a legacy { label, onClick|onPress } descriptor from a ReactNode.
function isEmptyStateAction(
  action: EmptyStateAction | ReactNode,
): action is EmptyStateAction {
  return (
    typeof action === 'object' &&
    action !== null &&
    !isValidElement(action) &&
    'label' in action &&
    typeof (action as EmptyStateAction).label === 'string' &&
    (typeof (action as EmptyStateAction).onClick === 'function' ||
      typeof (action as EmptyStateAction).onPress === 'function')
  )
}

// EmptyStateActionSlot renders either a legacy action descriptor or a custom ReactNode.
function EmptyStateActionSlot({
  action,
  isCompact,
}: {
  action: EmptyStateAction | ReactNode
  isCompact: boolean
}) {
  if (!action) return null
  const marginClass = isCompact ? 'mt-3' : 'mt-4'
  if (isEmptyStateAction(action)) {
    const handler = action.onClick ?? action.onPress
    return (
      <Button
        variant="outline"
        size={isCompact ? 'sm' : 'default'}
        onClick={handler}
        className={marginClass}
      >
        {action.onClick ? <LuPlus className="mr-1.5 size-4" /> : null}
        {action.label}
      </Button>
    )
  }
  return <div className={marginClass}>{action}</div>
}

// EmptyState renders a placeholder for empty lists or panels.
export function EmptyState({
  icon,
  motif,
  title,
  description,
  note,
  action,
  className,
  variant = 'default',
  compact = false,
}: EmptyStateProps) {
  const isCompact = compact || variant === 'compact'
  const paddingClass = isCompact
    ? 'p-4'
    : variant === 'panel'
      ? 'border-foreground/10 bg-foreground/5 rounded-md border'
      : 'p-8'

  return (
    <div
      data-empty-state
      className={cn(
        'flex flex-col items-center justify-center text-center',
        paddingClass,
        className,
      )}
    >
      {motif ? (
        motif
      ) : (
        <div
          className={cn(
            'bg-muted/50 flex items-center justify-center rounded-full',
            isCompact ? 'size-10' : 'size-14',
          )}
        >
          {icon ?? (
            <LuFolderOpen
              className={cn(
                'text-foreground-alt',
                isCompact ? 'size-5' : 'size-7',
              )}
            />
          )}
        </div>
      )}
      <h3
        className={cn(
          'text-foreground font-medium',
          isCompact ? 'mt-2 text-sm' : 'mt-4 text-base',
        )}
      >
        {title}
      </h3>
      {description ? (
        <p
          className={cn(
            'text-foreground-alt',
            isCompact ? 'mt-1 text-xs' : 'mt-2 text-sm',
          )}
        >
          {description}
        </p>
      ) : null}
      <EmptyStateActionSlot action={action} isCompact={isCompact} />
      {note ? (
        <p className="text-foreground-alt/62 mt-2 text-xs">{note}</p>
      ) : null}
    </div>
  )
}
