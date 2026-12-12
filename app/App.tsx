import React from 'react'
import { isDesktop } from '@aptre/bldr'

import { DebugBridgeProvider } from '@s4wave/web/debug/DebugBridgeProvider.js'
import { loadThemeSelection } from '@s4wave/web/style/theme/theme.js'

import { AppAPI, type AppAPIProps } from './AppAPI.js'
import { AppShell } from './AppShell.js'
import { EditorShell } from './EditorShell.js'
import { FileDropGuard } from './FileDropGuard.js'

import './debug/spacewave-global.js'
import '@s4wave/web/style/app.css'

loadThemeSelection()

// AppProps selects the runtime connection. Omitting resourceClient keeps the
// Bldr WebView transport.
export type AppProps = Pick<AppAPIProps, 'resourceClient'>

// App is the primary entrypoint for the web app.
export const App: React.FC<AppProps> = (connection) => {
  return (
    <AppShell
      windowFrame={{
        title: 'Spacewave',
        topBar: { hidden: !isDesktop },
      }}
    >
      <FileDropGuard />
      {import.meta.env?.DEV && <DebugBridgeProvider />}
      <AppAPI {...connection}>
        <EditorShell />
      </AppAPI>
    </AppShell>
  )
}

// AppEntrypoint renders App when loaded into a Bldr WebView.
export default function AppEntrypoint() {
  return <App />
}
