import type React from 'react'

import type { StaticConfigTypeRegistration } from './configtype.js'
import { ConfigTypeRegistryContext } from './config-type-registry-context.js'

// ConfigTypeRegistryProviderProps are the props for ConfigTypeRegistryProvider.
interface ConfigTypeRegistryProviderProps {
  staticConfigTypes: StaticConfigTypeRegistration[]
  children: React.ReactNode
}

// ConfigTypeRegistryProvider supplies a static config type list via context.
export function ConfigTypeRegistryProvider({
  staticConfigTypes,
  children,
}: ConfigTypeRegistryProviderProps) {
  return (
    <ConfigTypeRegistryContext.Provider value={staticConfigTypes}>
      {children}
    </ConfigTypeRegistryContext.Provider>
  )
}
