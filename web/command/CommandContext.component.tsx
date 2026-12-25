import { useCallback, useMemo, useRef, type ReactNode } from 'react'
import { useWatchStateRpc } from '@aptre/bldr-react'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useResourcesContext } from '@aptre/bldr-sdk/hooks/ResourcesContext.js'
import {
  isResourceLifecycleError,
  type Client as ResourceClient,
} from '@aptre/bldr-sdk/resource/client.js'
import type { Root } from '@s4wave/sdk/root'
import { useParentStateNamespace } from '@s4wave/web/state/state.js'
import type { LookupMethod } from 'starpc'
import { CommandSurface } from '@s4wave/sdk/command/command.pb.js'
import {
  CommandRegistryResourceServiceClient,
  type CommandRegistryResourceService,
} from '@s4wave/sdk/command/registry/registry_srpc.pb.js'
import {
  WatchCommandsRequest,
  WatchCommandsResponse,
  type CommandState,
} from '@s4wave/sdk/command/registry/registry.pb.js'

import {
  CommandContext,
  readCommandStates,
  type CommandContextValue,
  type OpenCommandHandler,
  type SubItem,
} from './command-context.js'

export type { SubItem, SubItemsCallback } from './command-context.js'

const commandWatchRetryOpts = {
  errorCb(err: unknown) {
    if (isResourceLifecycleError(err)) return
    console.warn('Retry: retrying after error', { error: err })
  },
}

// CommandProvider subscribes to the command registry and provides command
// state and invocation to descendant components.
export function CommandProvider({
  rootResource,
  children,
}: {
  rootResource: Resource<Root>
  children: ReactNode
}) {
  const root = rootResource.value
  const resources = useResourcesContext()
  const resourceClient = resources?.client ?? null
  const openCommandRef = useRef<OpenCommandHandler | null>(null)
  const deviceState = useParentStateNamespace()

  const watchFn = useCallback(
    (
      _: WatchCommandsRequest,
      signal: AbortSignal,
    ): AsyncIterable<WatchCommandsResponse> | null => {
      if (!root) return null
      const svc: CommandRegistryResourceService =
        new CommandRegistryResourceServiceClient(root.client)
      return svc.WatchCommands({ surface: CommandSurface.WEB }, signal)
    },
    [root],
  )

  const watchState = useWatchStateRpc<
    WatchCommandsResponse,
    WatchCommandsRequest
  >(
    watchFn,
    { surface: CommandSurface.WEB },
    WatchCommandsRequest.equals,
    WatchCommandsResponse.equals,
    commandWatchRetryOpts,
  )

  const service = useMemo<CommandRegistryResourceService | null>(() => {
    if (!root) return null
    return new CommandRegistryResourceServiceClient(root.client)
  }, [root])

  const adoptResource = useCallback(
    (resourceId: number): (() => void) | null => {
      if (!root || resourceId === 0 || root.resourceRef.released) return null
      const ref = root.resourceRef.createRef(resourceId)
      return () => ref.release()
    },
    [root],
  )

  const attachResource = useCallback(
    (
      label: string,
      mux: LookupMethod,
      signal?: AbortSignal,
    ): Promise<{ resourceId: number; cleanup: () => void }> => {
      const client: ResourceClient | null = resourceClient
      if (!client) {
        return Promise.reject(new Error('resource client unavailable'))
      }
      return client.attachResource(label, mux, signal)
    },
    [resourceClient],
  )

  const registerOpenCommand = useCallback(
    (handler: OpenCommandHandler): (() => void) => {
      openCommandRef.current = handler
      return () => {
        if (openCommandRef.current === handler) {
          openCommandRef.current = null
        }
      }
    },
    [],
  )

  const openCommand = useCallback((commandId: string) => {
    openCommandRef.current?.(commandId)
  }, [])

  const invokeCommand = useCallback(
    (commandId: string, args?: Record<string, string>) => {
      if (!service) return
      service
        .InvokeCommand({ commandId, args, surface: CommandSurface.WEB })
        .catch((err) => {
          console.error('InvokeCommand failed:', commandId, err)
        })
    },
    [service],
  )

  const getSubItems = useCallback(
    async (
      commandId: string,
      query: string,
      signal: AbortSignal,
    ): Promise<SubItem[]> => {
      if (!service) return []
      const resp = await service.GetSubItems(
        { commandId, query, surface: CommandSurface.WEB },
        signal,
      )
      return (resp.items ?? []).flatMap((item) =>
        item.id
          ? [
              {
                id: item.id,
                label: item.label ?? '',
                description: item.description || undefined,
                iconName: item.iconName || undefined,
                experimental: item.experimental ?? false,
              },
            ]
          : [],
      )
    },
    [service],
  )

  const commands = useMemo<CommandState[]>(
    () => readCommandStates(watchState?.commands),
    [watchState],
  )

  const value = useMemo<CommandContextValue>(
    () => ({
      commands,
      invokeCommand,
      openCommand,
      service,
      adoptResource,
      attachResource,
      getSubItems,
      registerOpenCommand,
      deviceState,
    }),
    [
      commands,
      invokeCommand,
      openCommand,
      service,
      adoptResource,
      attachResource,
      getSubItems,
      registerOpenCommand,
      deviceState,
    ],
  )

  return (
    <CommandContext.Provider value={value}>{children}</CommandContext.Provider>
  )
}
