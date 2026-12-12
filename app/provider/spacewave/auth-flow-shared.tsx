import type { MouseEventHandler, ReactNode } from 'react'
import { FcGoogle } from 'react-icons/fc'
import { LuGithub } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'

export function ProviderIcon({
  provider,
  className,
}: {
  provider: string
  className?: string
}) {
  if (provider === 'google') return <FcGoogle className={className} />
  if (provider === 'github') return <LuGithub className={className} />
  return null
}

export function AuthCard({
  children,
  className,
}: {
  children: ReactNode
  className?: string
}) {
  return (
    <div
      className={cn(
        'border-foreground/20 bg-background-get-started rounded-lg border p-5 shadow-lg backdrop-blur-sm',
        className,
      )}
    >
      {children}
    </div>
  )
}

export function AuthStatusPanel({
  icon,
  message,
  children,
}: {
  icon: ReactNode
  message: ReactNode
  children?: ReactNode
}) {
  return (
    <AuthCard>
      <div className="flex flex-col items-center gap-4 text-center">
        {icon}
        <p className="text-foreground-alt text-sm">{message}</p>
        {children}
      </div>
    </AuthCard>
  )
}

export function AuthPrimaryActionButton({
  onClick,
  icon,
  children,
  disabled,
  type = 'button',
}: {
  onClick?: MouseEventHandler<HTMLButtonElement>
  icon?: ReactNode
  children: ReactNode
  disabled?: boolean
  type?: 'button' | 'submit'
}) {
  return (
    <button
      type={type}
      onClick={onClick}
      disabled={disabled}
      className={cn(
        'w-full rounded-md border transition-all duration-300',
        'border-brand/30 bg-brand/10 hover:bg-brand/20',
        'disabled:cursor-not-allowed disabled:opacity-50',
        'flex h-10 items-center justify-center gap-2',
      )}
    >
      {icon}
      <span className="text-foreground text-sm">{children}</span>
    </button>
  )
}

export function AuthSecondaryActionButton({
  onClick,
  children,
  className,
}: {
  onClick?: MouseEventHandler<HTMLButtonElement>
  children: ReactNode
  className?: string
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={cn(
        'text-foreground-alt hover:text-foreground text-sm transition-colors',
        className,
      )}
    >
      {children}
    </button>
  )
}
