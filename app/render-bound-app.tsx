import { createRoot } from 'react-dom/client'
import { Client as SRPCClient } from 'starpc'
import { Client as ResourceClient } from '@aptre/bldr-sdk/resource/client.js'
import { ResourceServiceClient } from '@aptre/bldr-sdk/resource/resource_srpc.pb.js'

import { App } from './App.js'
import { openBoundSocketStream } from './bound-socket.js'

/**
 * renderBoundApp renders the app into root without the Bldr runtime, over the
 * Resource service a bound web listener serves at resourcePath.
 */
export function renderBoundApp(root: HTMLElement, resourcePath: string) {
  // Connect the SRPC Resource client to the bound listener WebSocket. Reloading
  // an expired page brings up the boot shell, which says how to get a new link.
  const url = new URL(resourcePath, location.href)
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
  const service = new ResourceServiceClient(
    new SRPCClient(openBoundSocketStream(url.href, () => location.reload())),
  )
  const resourceClient = new ResourceClient(
    service,
    new AbortController().signal,
  )

  // Mount the application root with the bound resource client.
  createRoot(root).render(<App resourceClient={resourceClient} />)
}
