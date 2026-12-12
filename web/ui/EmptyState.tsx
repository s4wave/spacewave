import { isValidElement, type ReactNode } from 'react'
import { LuFolderOpen, LuPlus } from 'react-icons/lu'
import { cn } from '@s4wave/web/style/utils.js'
import { Button } from './button.js'

/** EmptyStateAction describes a button configuration for EmptyState. */
export interface EmptyStateAction {
  label: string
  onClick: () => void
}

/** EmptyStateProps configures the placeholder for empty lists or panels. */
export interface EmptyStateProps {
  icon?: ReactNode
  title: string
  description?: string
  action?: EmptyStateAction | ReactNode
  className?: string
  variant?: 'default' | 'compact' | 'panel'
}

// isEmptyStateAction distinguishes a legacy { label, onClick } descriptor from a ReactNode.
function isEmptyStateAction(
  action: EmptyStateAction | ReactNode,
): action is EmptyStateAction {
  return (
    typeof action === 'object' &&
    action !== null &&
    !isValidElement(action) &&
    'label' in action &&
    'onClick' in action &&
    typeof (action as EmptyStateAction).label === 'string' &&
    typeof (action as EmptyStateAction).onClick === 'function'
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
    return (
      <Button
        variant="outline"
        size={isCompact ? 'sm' : 'default'}
        onClick={action.onClick}
        className={marginClass}
      >
        <LuPlus className="mr-1.5 size-4" />
        {action.label}
      </Button>
    )
  }
  return <div className={marginClass}>{action}</div>
}

// EmptyState renders a placeholder for empty lists or panels.
export function EmptyState({
  icon,
  title,
  description,
  action,
  className,
  variant = 'default',
}: EmptyStateProps) {
  const isCompact = variant === 'compact'
  const paddingClass = isCompact
    ? 'p-4'
    : variant === 'panel'
      ? 'border-foreground/10 bg-foreground/5 rounded-md border'
      : 'p-8'

  return (
    <div
      className={cn(
        'flex flex-col items-center justify-center text-center',
        paddingClass,
        className,
      )}
    >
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
    </div>
  )
}
