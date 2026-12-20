import { createContext } from 'react'

import {
  connectOSHost,
  type OSHostConnector,
  type OSHostDevice,
  type OSHostStatus,
} from './os-host.js'

/** OSHostState is an OS Config's host choice as the picker shows it. */
export interface OSHostState {
  status: OSHostStatus
  // devices lists the Space's Devices once read, ready or not.
  devices: OSHostDevice[]
  // chosen is the remembered host's Device key, or empty.
  chosen: string
  choose: (key: string) => void
  // retry reads the Devices again or links the refused host again.
  retry: () => void
}

/**
 * OSHostContext carries the open OS Config's host choice. Null means the
 * editor runs without a picker, as a test or fixture that binds the OS
 * service contexts itself.
 */
export const OSHostContext = createContext<OSHostState | null>(null)

/**
 * OSHostConnectorContext opens another Device's OS services. The default
 * validates the selected peer and Space before exposing any service.
 */
export const OSHostConnectorContext =
  createContext<OSHostConnector>(connectOSHost)
