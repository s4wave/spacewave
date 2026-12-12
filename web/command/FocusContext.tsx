import { use, useMemo, type ReactNode } from 'react'
import { CommandFocusContext } from '@s4wave/sdk/command/command.pb.js'

import { useIsTabActive } from '@s4wave/web/contexts/tab-active-context.js'

import {
  FocusContextStackContext,
  appendFocusContext,
  focusContextDomProps,
} from './focus-context.js'

export interface FocusContextProviderProps {
  focusContext: CommandFocusContext
  active?: boolean
  className?: string
  children?: ReactNode
}

export function FocusContextProvider({
  focusContext,
  active = true,
  className,
  children,
}: FocusContextProviderProps) {
  const parentStack = use(FocusContextStackContext)
  const stack = useMemo(
    () => appendFocusContext(parentStack, active ? focusContext : undefined),
    [parentStack, active, focusContext],
  )

  if (!active) return <>{children ?? null}</>

  return (
    <FocusContextStackContext.Provider value={stack}>
      <div className={className} {...focusContextDomProps(focusContext)}>
        {children ?? null}
      </div>
    </FocusContextStackContext.Provider>
  )
}

export interface FocusContextStackProviderProps {
  focusContext: CommandFocusContext
  active?: boolean
  children?: ReactNode
}

export function FocusContextStackProvider({
  focusContext,
  active = true,
  children,
}: FocusContextStackProviderProps) {
  const parentStack = use(FocusContextStackContext)
  const stack = useMemo(
    () => appendFocusContext(parentStack, active ? focusContext : undefined),
    [parentStack, active, focusContext],
  )

  return (
    <FocusContextStackContext.Provider value={stack}>
      {children ?? null}
    </FocusContextStackContext.Provider>
  )
}

export function ShellTabFocusContextProvider({
  children,
}: {
  children?: ReactNode
}) {
  const isTabActive = useIsTabActive()
  return (
    <FocusContextStackProvider
      focusContext={CommandFocusContext.SHELL_TAB}
      active={isTabActive}
    >
      {children ?? null}
    </FocusContextStackProvider>
  )
}
