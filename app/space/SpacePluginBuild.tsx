import { useId, useMemo, useRef, useState } from 'react'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'

import type { Space } from '@s4wave/sdk/space/space.js'
import { watchTask } from '@s4wave/sdk/forge/task.js'
import { State } from '@go/github.com/s4wave/spacewave/forge/task/task.pb.js'
import { type SpaceContainerContextValue } from '@s4wave/web/contexts/SpaceContainerContext.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { Button } from '@s4wave/web/ui/button.js'
import { Input } from '@s4wave/web/ui/input.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'
import { isValidSpacePluginId } from '@s4wave/core/space/world/world.js'

import { SpacePluginWorkbench } from './SpacePluginWorkbench.js'
import { SpacePluginObjects } from './SpacePluginObjects.js'
import { SpacePluginSourcePicker } from './SpacePluginSourcePicker.js'
import { SpacePluginDevicePicker } from './SpacePluginDevicePicker.js'
import {
  readBuildDeviceChoice,
  type BuildDeviceChoice,
} from './space-plugin-devices.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'

interface SubmittedBuild {
  jobKey: string
  taskKey: string
}

// BUILD_MILLI_CPU sets the build's Worker CPU request to one core. The build
// also requests 2 GiB of memory.
const BUILD_MILLI_CPU = 1000n
const BUILD_MEMORY_BYTES = 2n << 30n

/** SpacePluginBuild uses the open Space's inventory and existing Forge execution. */
export function SpacePluginBuild({
  space,
}: {
  space: Space | null | undefined
}) {
  const context = SpaceContainerContext.useContextSafe()
  if (!space || !context) return null
  return <BuildPanel key={space.id} space={space} context={context} />
}

interface BuildSelections {
  sourceKey: string
  deviceKey: string
  manifestId: string
}

/**
 * useBuildChoices lists the Space's source folders and build devices. A failed
 * read keeps the lists it last read and returns its failure beside them.
 */
function useBuildChoices(
  spaceWorldResource: SpaceContainerContextValue['spaceWorldResource'],
) {
  const choicesResource = useWorldQuery(
    spaceWorldResource,
    async (world, signal) => {
      const [sources, deviceKeys] = await Promise.all([
        world.listObjectsWithType('unixfs/fs-node', signal),
        world.listObjectsWithType(DeviceTypeID, signal),
      ])
      const devices: BuildDeviceChoice[] = await Promise.all(
        deviceKeys.map((key) => readBuildDeviceChoice(world, key, signal)),
      )
      return { sources, devices }
    },
    [],
  )
  const choices = resourceContent(choicesResource)

  return {
    sources: choices?.sources ?? [],
    devices: choices?.devices ?? [],
    choicesError: choicesResource.error,
    choicesRetry: choicesResource.retry,
  }
}

/**
 * useSpacePluginBuild queues a pinned build for the selections and watches its
 * task. The watch releases on panel close, but an immutable build keeps
 * running.
 */
function useSpacePluginBuild(
  space: Space,
  spaceWorldResource: SpaceContainerContextValue['spaceWorldResource'],
  { sourceKey, deviceKey, manifestId }: BuildSelections,
  deviceLabel: string,
  onSubmitted: (jobKey: string) => void,
) {
  const [submitted, setSubmitted] = useState<SubmittedBuild | null>(null)
  const [pending, setPending] = useState(false)
  const [error, setError] = useState('')

  const status = useStreamingResource(
    spaceWorldResource,
    async function* (world, signal) {
      if (submitted) {
        yield* watchTask(world, submitted.taskKey, signal)
      }
    },
    [submitted],
  )
  const request = useMemo(
    () => ({ sourceKey, deviceKey, manifestId: manifestId.trim() }),
    [sourceKey, deviceKey, manifestId],
  )

  // Show only the current submission's state while a new watch starts.
  const task = status.loading ? undefined : status.value
  const result = task?.result
  const building =
    submitted != null && task?.taskState !== State.TaskState_COMPLETE
  const canBuild =
    sourceKey !== '' &&
    deviceKey !== '' &&
    isValidSpacePluginId(request.manifestId) &&
    !pending &&
    !building

  // Queue a pinned build without tying its lifetime to this panel.
  async function build() {
    if (!canBuild) return
    setPending(true)
    setError('')
    try {
      const response = await space.buildSpacePlugin({
        ...request,
        platformId: 'js',
        milliCpu: BUILD_MILLI_CPU,
        memoryBytes: BUILD_MEMORY_BYTES,
      })
      if (!response.jobKey || !response.taskKey) {
        throw new Error('Build returned no job')
      }
      setSubmitted({
        jobKey: response.jobKey,
        taskKey: response.taskKey,
      })
      onSubmitted(response.jobKey)
    } catch (cause) {
      setError(String(cause))
    } finally {
      setPending(false)
    }
  }

  return {
    request,
    submitted,
    pending,
    error,
    status,
    building,
    canBuild,
    build,
    message: buildMessage(
      result,
      building,
      task?.taskState,
      request.manifestId,
      deviceLabel,
    ),
  }
}

/** buildMessage returns the status line for the build result. */
function buildMessage(
  result:
    | { success?: boolean; canceled?: boolean; failError?: string }
    | undefined,
  building: boolean,
  taskState: State | undefined,
  manifestId: string,
  deviceLabel: string,
): string {
  if (result?.success === true) {
    return `${manifestId || 'Plugin'} installed. Its status appears in the installed list.`
  }
  if (result?.canceled) return 'Build canceled. You can build again.'
  if (result?.failError) return result.failError
  if (building) {
    const target = manifestId || 'plugin'
    const host = deviceLabel || 'selected device'
    if (taskState === State.TaskState_CHECKING) {
      return `Installing ${target}…`
    }
    if (taskState === State.TaskState_RUNNING) {
      return `Building ${target} on ${host}…`
    }
    return `Queued ${target} on ${host}…`
  }
  return ''
}

const touchTargetClass = '[@media(pointer:coarse)]:min-h-11'

/** BuildAuthoringDialog hosts the source-and-preview workbench for the manifest. */
function BuildAuthoringDialog({
  open,
  onOpenChange,
  request,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  request: BuildSelections
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent variant="editor">
        <DialogHeader variant="editor">
          <DialogTitle variant="editor">Edit {request.manifestId}</DialogTitle>
          <DialogDescription>
            Source changes update this preview. Close it and build to publish a
            new plugin version into the Space.
          </DialogDescription>
        </DialogHeader>
        {open && <SpacePluginWorkbench request={request} />}
      </DialogContent>
    </Dialog>
  )
}

function BuildPanel({
  space,
  context,
}: {
  space: Space
  context: SpaceContainerContextValue
}) {
  // Selections remain personal. Source and build state come from the open
  // World.
  const id = useId()
  const { spaceWorldResource, navigateToObjects } = context
  const { sources, devices, choicesError, choicesRetry } =
    useBuildChoices(spaceWorldResource)

  // Hold the person's selections and queue their build.
  const [sourceKey, setSourceKey] = useState('')
  const [deviceKey, setDeviceKey] = useState('')
  const [manifestId, setManifestId] = useState('')
  const manifestIdEditedRef = useRef(false)
  const [authoring, setAuthoring] = useState(false)
  const handleSelectSource = (nextKey: string) => {
    setSourceKey(nextKey)
    if (!manifestIdEditedRef.current || manifestId === '') {
      const folderName = nextKey.split('/').filter(Boolean).pop() ?? ''
      setManifestId(folderName)
    }
  }
  const selectedDeviceLabel =
    devices.find((device) => device.key === deviceKey)?.label || deviceKey
  const {
    request,
    submitted,
    pending,
    error,
    status,
    building,
    canBuild,
    build,
    message,
  } = useSpacePluginBuild(
    space,
    spaceWorldResource,
    {
      sourceKey,
      deviceKey,
      manifestId,
    },
    selectedDeviceLabel,
    (jobKey) => navigateToObjects([jobKey]),
  )
  const locked = pending || building

  // Use the existing settings layout and a retained source-and-preview dialog.
  return (
    <details className="border-foreground/6 bg-background-card/30 rounded-lg border px-3.5 py-2">
      <summary className="text-foreground cursor-pointer py-1 text-xs font-medium select-none [@media(pointer:coarse)]:min-h-11 [@media(pointer:coarse)]:py-3.5">
        Build a TypeScript plugin
      </summary>
      <div className="mt-3 space-y-3">
        <p className="text-foreground-alt/70 text-xs">
          Choose a source folder (app.ts and view.tsx, or bldr.yaml) and a
          registered build device. A completed build installs into this Space.
        </p>
        {choicesError && (
          <ViewerStatus
            state="failed"
            message={`Could not read the source folders and build devices: ${choicesError.message}`}
            retry={choicesRetry}
          />
        )}
        <SpacePluginSourcePicker
          label="Source folder"
          value={sourceKey}
          sources={sources}
          placeholder={
            sources.length || choicesError
              ? 'Choose a source folder'
              : 'Add a source folder to this Space'
          }
          disabled={locked}
          onChange={handleSelectSource}
        >
          {sourceKey && (
            <Button
              size="sm"
              variant="ghost"
              className={touchTargetClass}
              onClick={() => navigateToObjects([sourceKey])}
            >
              Edit source
            </Button>
          )}
        </SpacePluginSourcePicker>
        <SpacePluginDevicePicker
          label="Build device"
          value={deviceKey}
          devices={devices}
          placeholder={
            devices.length || choicesError
              ? 'Choose a build device'
              : 'Register a device in Computers first'
          }
          disabled={locked}
          onChange={setDeviceKey}
        />
        <div className="space-y-1">
          <label htmlFor={`${id}-manifest`} className="text-xs">
            Plugin manifest ID
          </label>
          <Input
            id={`${id}-manifest`}
            value={manifestId}
            onChange={(event) => {
              setManifestId(event.target.value)
              manifestIdEditedRef.current = event.target.value !== ''
            }}
            placeholder="my-colors"
            variant="plugin"
            className={touchTargetClass}
            disabled={locked}
          />
        </div>
        <div className="flex flex-wrap gap-2">
          <Button
            size="sm"
            variant="brandOutline"
            className={touchTargetClass}
            disabled={!canBuild}
            onClick={() => void build()}
          >
            {building ? 'Building…' : 'Build'}
          </Button>
          <Button
            size="sm"
            variant="ghost"
            className={touchTargetClass}
            disabled={!canBuild}
            onClick={() => setAuthoring(true)}
          >
            Edit with live preview
          </Button>
          {submitted && (
            <Button
              size="sm"
              variant="ghost"
              className={touchTargetClass}
              onClick={() => navigateToObjects([submitted.jobKey])}
            >
              Build logs
            </Button>
          )}
        </div>
        <div role="status" className="text-foreground-alt/70 text-xs">
          {building ? <LoadingInline label={message} /> : message}
        </div>
        <SpacePluginObjects
          space={space}
          manifestId={request.manifestId}
          onCreated={(key) => navigateToObjects([key])}
        />
        {error && (
          <p role="alert" className="text-destructive text-xs">
            {error}
          </p>
        )}
        {status.error && (
          <div role="alert" className="text-destructive text-xs">
            {status.error.message}
            <Button
              size="sm"
              variant="ghost"
              className={touchTargetClass}
              onClick={status.retry}
            >
              Reconnect to build
            </Button>
          </div>
        )}
      </div>
      <BuildAuthoringDialog
        open={authoring}
        onOpenChange={setAuthoring}
        request={request}
      />
    </details>
  )
}
