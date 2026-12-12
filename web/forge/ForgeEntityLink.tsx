import { useCallback, type ReactNode } from 'react'

import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { cn } from '@s4wave/web/style/utils.js'

interface ForgeEntityLinkProps {
  objectKey: string
  icon?: ReactNode
  label?: string
  className?: string
  children?: ReactNode
}

// ForgeEntityLink renders a clickable link that navigates to a forge entity.
// The link uses SpaceContainerContext.navigateToObjects for in-space
// navigation.
export function ForgeEntityLink({
  objectKey,
  icon,
  label,
  className,
  children,
}: ForgeEntityLinkProps) {
  const container = SpaceContainerContext.useContextSafe()

  const onClick = useCallback(() => {
    container?.navigateToObjects([objectKey])
  }, [container, objectKey])

  if (!container) {
    return <span className={className}>{children ?? label ?? objectKey}</span>
  }

  return (
    <button
      type="button"
      onClick={onClick}
      className={cn(
        className ??
          'border-foreground/6 bg-background-card/30 hover:border-foreground/12 hover:bg-background-card/50 flex w-full items-center gap-2 rounded-lg border px-3 py-1.5 text-left transition-colors duration-150',
      )}
    >
      {icon}
      <span className="text-foreground flex-1 truncate font-mono text-xs">
        {children ?? label ?? objectKey}
      </span>
    </button>
  )
}
