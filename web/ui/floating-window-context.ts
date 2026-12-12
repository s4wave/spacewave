import { createContext, use } from 'react'
import { isDesktop } from '@aptre/bldr'

const MIN_Y_ELECTRON = 60

// FloatingWindowManagerContextValue is the value of
// FloatingWindowManagerContext, which manages z-index ordering for multiple
// floating windows.
export interface FloatingWindowManagerContextValue {
  bringToFront: (id: string) => void
  getZIndex: (id: string) => number
  register: (id: string) => void
  unregister: (id: string) => void
  subscribe: (callback: () => void) => () => void
}

// FloatingWindowManagerContext carries the z-index coordinator for floating windows.
export const FloatingWindowManagerContext =
  createContext<FloatingWindowManagerContextValue | null>(null)

// useFloatingWindowManager returns the window manager context.
export function useFloatingWindowManager() {
  return use(FloatingWindowManagerContext)
}

export interface FloatingWindowPosition {
  x: number
  y: number
}

export interface FloatingWindowSize {
  width: number
  height: number
}

export interface FloatingWindowState {
  position: FloatingWindowPosition
  size: FloatingWindowSize
  expanded: boolean
}

export const DEFAULT_FLOATING_WINDOW_POSITION: FloatingWindowPosition = {
  x: 16,
  y: isDesktop ? MIN_Y_ELECTRON : 16,
}

export const DEFAULT_FLOATING_WINDOW_SIZE: FloatingWindowSize = {
  width: 320,
  height: 240,
}

export const DEFAULT_FLOATING_WINDOW_STATE: FloatingWindowState = {
  position: DEFAULT_FLOATING_WINDOW_POSITION,
  size: DEFAULT_FLOATING_WINDOW_SIZE,
  expanded: false,
}
