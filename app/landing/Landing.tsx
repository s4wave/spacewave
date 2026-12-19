import { useCallback, useRef, useEffect, useState } from 'react'
import { useDocumentVisibility } from '@aptre/bldr-react'

import { QuickstartCommands } from '@s4wave/app/quickstart/QuickstartCommands.js'
import {
  getQuickstartPath,
  type QuickstartOption,
} from '@s4wave/app/quickstart/options.js'
import { useNavigate } from '@s4wave/web/router/router-context.js'
import LandingContent from './LandingContent.js'

import { CornerText } from './CornerText.js'
import { GetStartedSection } from './GetStartedSection.js'
import { useIsGridMode } from '@s4wave/app/shell-context.js'
import { useIsTabActive } from '@s4wave/app/shell-tab-context.js'
import { useSessionList } from '@s4wave/app/hooks/useSessionList.js'

const MIN_WIDTH_CORNER_TEXT = 480
const MIN_WIDTH_CONTENT = 335

export function Landing() {
  const navigate = useNavigate()
  const homeRef = useRef<HTMLDivElement>(null)
  const containerRef = useRef<HTMLDivElement>(null)
  const isGridMode = useIsGridMode()
  const isTabActive = useIsTabActive()
  const docVisible = useDocumentVisibility()
  const pageActive = isTabActive && docVisible === 'visible'
  const sessionResource = useSessionList()
  const sessions = sessionResource.value?.sessions
  const [visibility, setVisibility] = useState({
    scrollIndicator: true,
    cornerTextScroll: true,
    cornerTextWidth: true,
    tooNarrow: false,
  })

  useEffect(() => {
    const handleScroll = (event: Event) => {
      const scrollTop = (event.target as Element).scrollTop
      setVisibility((prev) => {
        const scrollIndicator = scrollTop <= 100
        const cornerTextScroll = scrollTop <= 20
        if (
          prev.scrollIndicator === scrollIndicator &&
          prev.cornerTextScroll === cornerTextScroll
        ) {
          return prev
        }
        return {
          ...prev,
          scrollIndicator,
          cornerTextScroll,
        }
      })
    }

    const checkWidth = () => {
      const containerWidth =
        containerRef.current?.clientWidth ?? window.innerWidth
      // Use window width for corner text since it's fixed-positioned to the
      // viewport.
      const windowWidth = window.innerWidth
      setVisibility((prev) => {
        const cornerTextWidth = windowWidth >= MIN_WIDTH_CORNER_TEXT
        const tooNarrow = containerWidth < MIN_WIDTH_CONTENT
        if (
          prev.cornerTextWidth === cornerTextWidth &&
          prev.tooNarrow === tooNarrow
        ) {
          return prev
        }
        return {
          ...prev,
          cornerTextWidth,
          tooNarrow,
        }
      })
    }

    checkWidth()

    if (containerRef.current) {
      const container = containerRef.current
      container.addEventListener('scroll', handleScroll, { passive: true })
      window.addEventListener('resize', checkWidth)

      const resizeObserver = new ResizeObserver(checkWidth)
      resizeObserver.observe(container)

      return () => {
        container.removeEventListener('scroll', handleScroll)
        window.removeEventListener('resize', checkWidth)
        resizeObserver.disconnect()
      }
    }
  }, [])

  const scrollDown = useCallback(() => {
    const homeHeight = homeRef.current?.clientHeight || 0
    containerRef.current?.scrollTo({
      top: homeHeight,
      behavior: 'smooth',
    })
  }, [])

  const handleQuickstartCommand = useCallback(
    (opt: QuickstartOption) => {
      navigate({ path: getQuickstartPath(opt) })
    },
    [navigate],
  )

  return (
    <div
      ref={containerRef}
      className="bg-background-landing landing-finish @container relative flex w-full flex-1 flex-col overflow-auto"
    >
      <QuickstartCommands onQuickstart={handleQuickstartCommand} />
      {visibility.tooNarrow && (
        <div className="bg-background/95 pointer-events-none absolute inset-0 z-50 flex flex-col items-center justify-center text-sm">
          <span
            className={
              pageActive
                ? 'text-foreground-alt animate-pulse'
                : 'text-foreground-alt'
            }
          >
            &larr; Wider please! &rarr;
          </span>
        </div>
      )}

      {isTabActive && (
        <CornerText
          show={
            visibility.cornerTextScroll &&
            visibility.cornerTextWidth &&
            !isGridMode
          }
        />
      )}

      <GetStartedSection
        homeRef={homeRef}
        showScrollIndicator={visibility.scrollIndicator}
        animateScrollIndicator={pageActive}
        scrollDown={scrollDown}
        sessions={sessions}
      />

      <LandingContent />
    </div>
  )
}
