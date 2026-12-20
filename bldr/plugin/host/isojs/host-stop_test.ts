import type { BackendAPI } from '../../../sdk/plugin.js'
import * as mock from 'starpc/mock'

// TIMERS is replaced by the Go test with the number of interval timers.
declare const TIMERS: number

// main holds one host RPC open while TIMERS interval timers tick. Once the
// timers have delivered 50 callbacks it makes a second RPC to report that
// timer delivery continued while the first call was blocked.
export default async function main(backendAPI: BackendAPI) {
  const client = new mock.MockClient(backendAPI.client)
  let ticks = 0
  for (let i = 0; i < TIMERS; i++) {
    setInterval(() => {
      ticks++
      if (ticks === 50) {
        void client.MockRequest({ body: 'ticked' })
      }
    }, 1)
  }
  await client.MockRequest({ body: 'blocked' })
}
