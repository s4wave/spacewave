/* eslint-disable react-doctor/rerender-state-only-in-handlers */
import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type HTMLAttributes,
  type ReactNode,
} from 'react'

import { cn } from '@s4wave/web/style/utils.js'

import { measurePanelSize, type PanelSize } from './panel-size.js'

export type { PanelSize } from './panel-size.js'

interface PanelSizeGateProps extends HTMLAttributes<HTMLDivElement> {
  minWidth?: number
  minHeight?: number
  fallback: ReactNode
  children: ReactNode
}

const defaultSize: PanelSize = {
  width: 0,
  height: 0,
  measured: false,
}

// PanelSizeGate renders a fallback when the panel's unscaled layout size is too small.
export function PanelSizeGate({
  minWidth = 0,
  minHeight = 0,
  fallback,
  children,
  className,
  ...props
}: PanelSizeGateProps) {
  const containerRefValue = useRef<HTMLDivElement | null>(null)
  const [container, setContainer] = useState<HTMLDivElement | null>(null)
  const [size, setSize] = useState<PanelSize>(defaultSize)
  const setMeasuredSize = useCallback((next: PanelSize) => {
    setSize((current) =>
      current.width === next.width &&
      current.height === next.height &&
      current.measured === next.measured
        ? current
        : next,
    )
  }, [])
  const containerRef = useCallback(
    (el: HTMLDivElement | null) => {
      containerRefValue.current = el
      setContainer(el)
      if (el) {
        queueMicrotask(() => {
          if (containerRefValue.current === el) {
            setMeasuredSize(measurePanelSize(el))
          }
        })
      }
    },
    [setMeasuredSize],
  )

  useEffect(() => {
    if (!container) return
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver((entries) => {
      for (const entry of entries) {
        setMeasuredSize(measurePanelSize(entry.target, entry.contentRect))
      }
    })
    observer.observe(container)
    return () => observer.disconnect()
  }, [container, setMeasuredSize])

  const tooSmall =
    size.measured &&
    ((minWidth > 0 && size.width < minWidth) ||
      (minHeight > 0 && size.height < minHeight))

  return (
    <div
      {...props}
      ref={containerRef}
      className={cn('h-full min-h-0 w-full min-w-0 overflow-hidden', className)}
    >
      {tooSmall ? fallback : children}
    </div>
  )
}
