import { BrowserStartupPhaseRail } from '@s4wave/app/loading/BrowserStartupPhaseRail.js'
import { useBrowserStartupProjection } from '@s4wave/app/loading/status/browser-startup.js'
import { useStaticHref } from '@s4wave/app/prerender/StaticContext.js'
import { usePath } from '@s4wave/web/router/router.js'
import { LoadingScreen } from '@s4wave/web/ui/loading/LoadingScreen.js'

import { useEffect } from 'react'

import {
  setExperimentalFeaturesEnabled,
  useExperimentalFeaturesEnabled,
} from '@s4wave/app/experimental-features.js'

import {
  PUBLIC_QUICKSTART_OPTIONS,
  QUICKSTART_OPTIONS,
  getQuickstartPath,
  isQuickstartOptionVisible,
  type QuickstartOption,
} from './options.js'
import { QuickstartUnavailable } from './QuickstartUnavailable.js'

// QuickstartRoute is what a /quickstart/{id} page can do for the browser.
type QuickstartRoute =
  // unknown: no quickstart has this id.
  | { state: 'unknown' }
  // locked: an experimental quickstart while experimental features are off.
  | { state: 'locked'; option: QuickstartOption }
  // forwarding: an experimental quickstart with no prerendered page. The page
  // replaces itself with the app's hash route, which boots the quickstart.
  | { state: 'forwarding'; option: QuickstartOption }
  // loading: a public quickstart whose page hands off to the app at boot.
  | { state: 'loading'; option: QuickstartOption }

function resolveQuickstartRoute(
  id: string,
  experimentalFeaturesEnabled: boolean,
): QuickstartRoute {
  const option = PUBLIC_QUICKSTART_OPTIONS.find((o) => o.id === id)
  if (option) return { state: 'loading', option }
  const hidden = QUICKSTART_OPTIONS.find(
    (o: QuickstartOption) =>
      o.id === id && !o.dynamic && !o.path && !o.hidden && o.experimental,
  )
  if (!hidden) return { state: 'unknown' }
  if (!isQuickstartOptionVisible(hidden, experimentalFeaturesEnabled)) {
    return { state: 'locked', option: hidden }
  }
  return { state: 'forwarding', option: hidden }
}

// QuickstartLoading presents browser preparation until hydration hands the
// route to the app. The startup projection retains diagnostic progress.
// isDev overrides the build mode for tests.
export function QuickstartLoading({ isDev }: { isDev?: boolean } = {}) {
  const path = usePath()
  const id = path.split('/').pop() ?? ''
  const experimentalFeaturesEnabled = useExperimentalFeaturesEnabled(isDev)
  const route = resolveQuickstartRoute(id, experimentalFeaturesEnabled)
  const landingHref = useStaticHref('/')
  const startup = useBrowserStartupProjection()

  const forwardPath =
    route.state === 'forwarding' ? getQuickstartPath(route.option) : null
  useEffect(() => {
    if (forwardPath) window.location.replace(`/#${forwardPath}`)
  }, [forwardPath])

  if (route.state === 'unknown') {
    return <QuickstartUnavailable quickstartId={id} homeHref={landingHref} />
  }
  if (route.state === 'locked') {
    return (
      <QuickstartUnavailable
        quickstartId={id}
        quickstartName={route.option.name}
        homeHref={landingHref}
        onEnableExperimental={() => setExperimentalFeaturesEnabled(true)}
      />
    )
  }
  const option = route.option

  return (
    <LoadingScreen
      view={{
        state: startup.view.state,
        title:
          startup.view.state === 'error'
            ? 'Unable to open your space'
            : option.id === 'drive'
              ? 'Preparing your Drive'
              : 'Preparing your workspace',
        detail: startup.view.detail,
        error: startup.view.error,
        onRetry: startup.view.onRetry,
      }}
      footer={<a href={landingHref}>Back to home</a>}
    >
      <BrowserStartupPhaseRail phases={startup.phases} />
    </LoadingScreen>
  )
}

// buildQuickstartMetadata generates page metadata for a quickstart option.
export function buildQuickstartMetadata(option: QuickstartOption) {
  return {
    title: `${option.name} - Spacewave`,
    description: option.seoDescription ?? option.description,
    canonicalPath: `/quickstart/${option.id}`,
  }
}
