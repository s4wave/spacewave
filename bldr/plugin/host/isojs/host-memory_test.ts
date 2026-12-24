import type { BackendAPI } from '../../../sdk/plugin.js'
import * as mock from 'starpc/mock'

// main sends small host RPCs back to back and keeps none of the responses.
export default async function main(backendAPI: BackendAPI) {
  const client = new mock.MockClient(backendAPI.client)
  for (;;) {
    await client.MockRequest({ body: 'ping' })
  }
}
