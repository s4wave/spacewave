import { TabContext } from './tab-context.js'

export type {
  ReplaceCurrentTabRequest,
  TabContextValue,
} from './tab-context.js'

// TabContextProvider provides tab operations to descendant components.
export const TabContextProvider = TabContext.Provider
