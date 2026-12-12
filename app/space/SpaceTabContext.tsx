import { useMemo, type ReactNode } from 'react'

import type { AddTabRequest } from '@s4wave/sdk/layout/layout.pb.js'
import { TabContextProvider } from '@s4wave/web/object/TabContext.js'
import { useTabContext } from '@s4wave/web/object/tab-context.js'

import { spaceAddTabRequest } from './space-tab-requests.js'

// SpaceTabContextProviderProps configures SpaceTabContextProvider.
interface SpaceTabContextProviderProps {
  parentPaths: readonly string[]
  children?: ReactNode
}

// SpaceTabContextProvider gives the viewers of a Space shown in a shell tab
// the shell tab's operations, with addTab opening a world or UnixFS object's
// tab at the object's route in this Space, so a viewer opens object tabs the same
// way in a shell tab as in an object layout.
export function SpaceTabContextProvider({
  parentPaths,
  children,
}: SpaceTabContextProviderProps) {
  const outer = useTabContext()
  const value = useMemo(
    () =>
      outer && !outer.isObjectLayout
        ? {
            ...outer,
            addTab: (request: AddTabRequest) =>
              outer.addTab(spaceAddTabRequest(request, parentPaths)),
          }
        : outer,
    [outer, parentPaths],
  )
  return <TabContextProvider value={value}>{children}</TabContextProvider>
}
