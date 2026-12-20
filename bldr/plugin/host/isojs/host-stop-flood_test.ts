import type { BackendAPI } from '../../../sdk/plugin.js'
import * as mock from 'starpc/mock'

// main sends 30 KiB host RPCs back to back so a frame write to /dev/out is
// usually in flight when the host stops.
export default async function main(backendAPI: BackendAPI) {
  const client = new mock.MockClient(backendAPI.client)
  const body = 'x'.repeat(30 * 1024)
  for (;;) {
    await client.MockRequest({ body })
  }
}
