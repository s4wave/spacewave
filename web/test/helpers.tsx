/**
 * Shared test wrapper components for reducing boilerplate across test files.
 */
import React from 'react'
import type { SetBottomBarOpenMenu } from '../frame/bottom-bar-context.js'
import { BottomBarRoot } from '@s4wave/web/frame/bottom-bar-root.js'

/**
 * TestWrapper wraps children in a minimal shared test shell.
 */
export function TestWrapper({ children }: { children: React.ReactNode }) {
  return <>{children}</>
}

/**
 * BottomBarWrapper wraps children in BottomBarRoot with mock handlers.
 *
 * Used by tests that need the bottom bar context (SessionFrame.test, etc).
 */
export function BottomBarWrapper({
  children,
  openMenu = '',
  setOpenMenu,
}: {
  children: React.ReactNode
  openMenu?: string
  setOpenMenu?: SetBottomBarOpenMenu
}) {
  return (
    <BottomBarRoot setOpenMenu={setOpenMenu ?? (() => {})} openMenu={openMenu}>
      {children}
    </BottomBarRoot>
  )
}
