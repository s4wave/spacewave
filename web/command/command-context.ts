import { createContext, use } from 'react'
import type { LookupMethod } from 'starpc'
import type { CommandRegistryResourceService } from '@s4wave/sdk/command/registry/registry_srpc.pb.js'
import type { CommandState } from '@s4wave/sdk/command/registry/registry.pb.js'
import type { StateNamespace } from '@s4wave/web/state/state.js'

// SubItem is an item in a command's sub-item list.
export interface SubItem {
  id: string
  label: string
  description?: string
  // iconName is a react-icons icon identifier (e.g. "LuLayoutGrid").
  iconName?: string
  // experimental renders the shared experimental marker.
  experimental?: boolean
}

// SubItemsCallback provides sub-items for a command's palette sub-list.
export type SubItemsCallback = (
  query: string,
  signal: AbortSignal,
) => Promise<SubItem[]>

// OpenCommandHandler opens the command palette focused on a command.
// For commands with sub-items, this opens directly in sub-item mode.
export type OpenCommandHandler = (commandId: string) => void

// CommandContextValue provides command registry state and operations.
export interface CommandContextValue {
  // commands is the full registry from WatchCommands.
  commands: CommandState[]
  // invokeCommand sends a command invocation through the registry.
  invokeCommand: (commandId: string, args?: Record<string, string>) => void
  // openCommand opens the command palette focused on a command.
  // For commands with sub-items, this opens directly in sub-item mode.
  openCommand: (commandId: string) => void
  // service is the command registry service client.
  service: CommandRegistryResourceService | null
  // adoptResource adopts a pending server resource and returns its release.
  adoptResource: (resourceId: number) => (() => void) | null
  // attachResource attaches a client-side handler resource to the root client.
  attachResource: (
    label: string,
    mux: LookupMethod,
    signal?: AbortSignal,
  ) => Promise<{ resourceId: number; cleanup: () => void }>
  // getSubItems fetches sub-items through the registry.
  getSubItems: (
    commandId: string,
    query: string,
    signal: AbortSignal,
  ) => Promise<SubItem[]>
  // registerOpenCommand registers the palette's open handler.
  // Called by CommandPalette on mount. Returns a cleanup function.
  registerOpenCommand: (handler: OpenCommandHandler) => () => void
  // deviceState is the state every window and tab on this device shares. A tab
  // has its own state, so a shortcut stored there would run nowhere else.
  deviceState: StateNamespace | null
}

// readCommandStates returns the registry's commands with every flag present. The
// wire leaves out a flag that is false, and a missing flag must not read as true.
export function readCommandStates(
  commands: readonly CommandState[] | undefined,
): CommandState[] {
  return (commands ?? []).map((state) => ({
    ...state,
    active: state.active ?? false,
    enabled: state.enabled ?? false,
  }))
}

// CommandContext holds the active command registry context value.
export const CommandContext = createContext<CommandContextValue | null>(null)

// emptyCommandContext is a no-op context value for components rendered
// outside a CommandProvider (e.g. in E2E tests without a live Root).
const emptyCommandContext: CommandContextValue = {
  commands: [],
  invokeCommand: () => {},
  openCommand: () => {},
  service: null,
  adoptResource: () => null,
  attachResource: () => Promise.resolve({ resourceId: 0, cleanup: () => {} }),
  getSubItems: () => Promise.resolve([]),
  registerOpenCommand: () => () => {},
  deviceState: null,
}

// useCommandContext returns the command context value, or a no-op
// default context value if no CommandProvider is present in the tree.
export function useCommandContext(): CommandContextValue {
  return use(CommandContext) ?? emptyCommandContext
}

// useCommands returns the current command registry state.
export function useCommands(): CommandState[] {
  return useCommandContext().commands
}

// useInvokeCommand returns a function to invoke commands by ID.
export function useInvokeCommand(): CommandContextValue['invokeCommand'] {
  return useCommandContext().invokeCommand
}

// useOpenCommand returns a function to open the palette focused on a command.
export function useOpenCommand(): CommandContextValue['openCommand'] {
  return useCommandContext().openCommand
}

// useCommandService returns the command registry service client.
export function useCommandService(): CommandRegistryResourceService | null {
  return useCommandContext().service
}
