import { useCallback } from 'react'

import type { WasiVmWindow } from '@s4wave/sdk/vm/wasivm.pb.js'
import { WasiVmTypeID } from '@s4wave/sdk/vm/wasivm_typeid.pb.js'
import { createObjectLinkAddTabRequest } from '@s4wave/web/object/object-link-utils.js'
import { useTabContext } from '@s4wave/web/object/tab-context.js'
import { localNavigation } from '@s4wave/web/router/history-router-context.js'
import { useNavigate, usePath } from '@s4wave/web/router/router-context.js'

// WasiVmWindowRoute identifies one window of one run of a VM.
export interface WasiVmWindowRoute {
  run: bigint
  id: number
}

// windowPathPattern matches a window's viewer path, window/<run>/<id>.
const windowPathPattern = /^\/?window\/(\d+)\/(\d+)\/?$/

// parseWindowPath reads the window a viewer path selects, or null when the
// path selects the VM.
export function parseWindowPath(path: string): WasiVmWindowRoute | null {
  const m = windowPathPattern.exec(path)
  return m ? { run: BigInt(m[1]), id: Number(m[2]) } : null
}

// formatWindowPath returns the viewer path of a window.
export function formatWindowPath(route: WasiVmWindowRoute): string {
  return `window/${route.run}/${route.id}`
}

// windowLabel labels a window by its title, else its app id, else its id.
export function windowLabel(w: WasiVmWindow): string {
  return w.title || w.appId || `Window ${w.id ?? 0}`
}

// WasiVmWindowView is the window a VM viewer's path selects, with the actions
// that move between the VM's view and its windows.
export interface WasiVmWindowView {
  // route is the window the path selects, or null for the VM's view.
  route: WasiVmWindowRoute | null
  // shownWindow is the named window while this run lists it.
  shownWindow?: WasiVmWindow
  // showDesktop returns the viewer to the VM's view.
  showDesktop: () => void
  // showWindow shows a window of this run in this viewer.
  showWindow: (id: number) => void
  // openWindow opens a window of this run in a tab of its own, or in this
  // viewer outside a tab host.
  openWindow: (id: number) => void
}

// useWasiVmWindowRoute reads the window the viewer path selects among the
// windows of run runGeneration of the VM objectKey. Its paths stay inside the
// viewer: the host resolves them against the VM's object path.
export function useWasiVmWindowRoute(
  objectKey: string,
  runGeneration: bigint,
  windows: WasiVmWindow[] | undefined,
): WasiVmWindowView {
  const route = parseWindowPath(usePath())
  const navigate = useNavigate()
  const tabContext = useTabContext()
  const shownWindow =
    route?.run === runGeneration
      ? windows?.find((w) => w.id === route.id)
      : undefined

  const showDesktop = useCallback(
    () => navigate(localNavigation({ path: '/' })),
    [navigate],
  )
  const showWindow = useCallback(
    (id: number) =>
      navigate(
        localNavigation({
          path: '/' + formatWindowPath({ run: runGeneration, id }),
        }),
      ),
    [navigate, runGeneration],
  )
  const openWindow = (id: number) => {
    if (!tabContext) {
      showWindow(id)
      return
    }
    const w = windows?.find((w) => w.id === id)
    void tabContext
      .addTab(
        createObjectLinkAddTabRequest({
          objectKey,
          objectType: WasiVmTypeID,
          label: w ? windowLabel(w) : undefined,
          path: formatWindowPath({ run: runGeneration, id }),
          currentTabId: tabContext.tabId,
        }),
      )
      .catch((err) => console.warn('WasiVmWindow: failed to add tab:', err))
  }
  return { route, shownWindow, showDesktop, showWindow, openWindow }
}
