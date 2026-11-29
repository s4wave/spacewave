import { useCallback, useEffect, useId, useReducer } from 'react'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'

import { DeviceTypeID } from '@s4wave/sdk/device/device.js'
import { MakeSplatOp } from '@s4wave/sdk/scene/capture/capture.pb.js'
import { MakeSplatOpTypeID } from '@s4wave/sdk/scene/capture/capture_typeid.pb.js'
import { getUnixFSBaseName } from '@s4wave/sdk/unixfs/path.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
import { SpaceContentsContext } from '@s4wave/web/contexts/contexts.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { Button } from '@s4wave/web/ui/button.js'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'
import { Input } from '@s4wave/web/ui/input.js'

import { watchCardDevices, type CardDevice } from './card-devices.js'

// noDevices is the read of a Space whose Devices are still being listed.
const noDevices: Record<string, CardDevice> = {}

// FlowgraphRunTypeID is the run's type, which its process binding names.
const FlowgraphRunTypeID = 'flowgraph-run'

/**
 * MakeSplatStart is the start of the capture, as MakeSplat.tla names it:
 * idle until Start, applying the op, refused by it, approving the run's
 * process binding, unapproved when that failed, or started.
 */
export type MakeSplatStart =
  | { kind: 'idle' }
  | { kind: 'applying' }
  | { kind: 'refused'; message: string }
  | { kind: 'approving'; runKey: string }
  | { kind: 'unapproved'; runKey: string; message: string }
  | { kind: 'started' }

/**
 * MakeSplatState holds the person's choice and the start. The Devices come
 * from their watch, not this state, so chosenDevice drops a choice whose
 * Device no longer offers a card.
 */
export interface MakeSplatState {
  deviceKey: string
  name: string
  start: MakeSplatStart
}

export type MakeSplatAction =
  | { type: 'choose'; key: string }
  | { type: 'rename'; name: string }
  | { type: 'start' }
  | { type: 'applied'; runKey: string }
  | { type: 'refused'; message: string }
  | { type: 'approve' }
  | { type: 'approved' }
  | { type: 'unapproved'; message: string }

// editable reports whether the person may still change the choice and start.
function editable(start: MakeSplatStart): boolean {
  return start.kind === 'idle' || start.kind === 'refused'
}

/** makeSplatReducer moves the dialog between the states MakeSplat.tla checks. */
export function makeSplatReducer(
  state: MakeSplatState,
  action: MakeSplatAction,
): MakeSplatState {
  switch (action.type) {
    case 'choose':
      if (!editable(state.start)) return state
      return { ...state, deviceKey: action.key }
    case 'rename':
      if (!editable(state.start)) return state
      return { ...state, name: action.name }
    case 'start':
      if (!editable(state.start)) return state
      return { ...state, start: { kind: 'applying' } }
    case 'applied':
      return { ...state, start: { kind: 'approving', runKey: action.runKey } }
    case 'refused':
      return { ...state, start: { kind: 'refused', message: action.message } }
    case 'approve':
      if (state.start.kind !== 'unapproved') return state
      return {
        ...state,
        start: { kind: 'approving', runKey: state.start.runKey },
      }
    case 'approved':
      return { ...state, start: { kind: 'started' } }
    case 'unapproved':
      if (state.start.kind !== 'approving') return state
      return {
        ...state,
        start: {
          kind: 'unapproved',
          runKey: state.start.runKey,
          message: action.message,
        },
      }
  }
}

/** splatName derives a name of one key segment from the video's file name. */
export function splatName(path: string): string {
  const base = getUnixFSBaseName(path).replace(/\.[^.]*$/, '')
  return base
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, '-')
    .replace(/^-+|-+$/g, '')
}

/** validSplatName reports whether the op accepts name as one key segment. */
export function validSplatName(name: string): boolean {
  return name !== '' && !name.includes('/')
}

/** chosenDevice returns the chosen key while its Device offers a card. */
export function chosenDevice(
  state: MakeSplatState,
  devices: Record<string, CardDevice>,
): string {
  return (devices[state.deviceKey]?.cards ?? 0) > 0 ? state.deviceKey : ''
}

export interface MakeSplatDialogProps {
  // driveKey is the UnixFS object holding the video.
  driveKey: string
  // path is the video's path in driveKey.
  path: string
  onClose: () => void
}

/**
 * MakeSplatDialog starts the capture Flowgraph on a Drive's video file. It
 * offers the Space's Devices whose Forge Worker has a graphics card, applies
 * the Make a splat op, approves the run for this Session and opens it.
 */
export function MakeSplatDialog(props: MakeSplatDialogProps) {
  const space = SpaceContainerContext.useContextSafe()
  if (!space) return null
  return (
    <MakeSplatDialogContent
      {...props}
      worldState={space.spaceWorldResource}
      navigateToObjects={space.navigateToObjects}
    />
  )
}

function MakeSplatDialogContent({
  driveKey,
  path,
  onClose,
  worldState,
  navigateToObjects,
}: MakeSplatDialogProps & {
  worldState: Resource<IWorldState>
  navigateToObjects: (keys: string[]) => void
}) {
  const nameId = useId()
  const world = useResourceValue(worldState)
  const contents = useResourceValue(SpaceContentsContext.useContext())
  const [state, dispatch] = useReducer(
    makeSplatReducer,
    path,
    (path): MakeSplatState => ({
      deviceKey: '',
      name: splatName(path),
      start: { kind: 'idle' },
    }),
  )

  // List the Space's Devices, then watch each for its graphics cards.
  const deviceKeys = useWorldQuery(
    worldState,
    (world, signal) => world.listObjectsWithType(DeviceTypeID, signal),
    [],
  )
  const keys = deviceKeys.value
  const cardDevices = useStreamingResource(
    worldState,
    (world, signal) => watchCardDevices(world, keys ?? [], signal),
    [keys],
  )
  const devices = cardDevices.value?.devices ?? noDevices
  const cardKeys = (keys ?? []).filter((key) => (devices[key]?.cards ?? 0) > 0)
  const deviceKey = chosenDevice(state, devices)
  const { start } = state
  const canEdit = editable(start)

  // Apply the op, then approve the run's process binding.
  const handleStart = useCallback(async () => {
    if (!world || !deviceKey) return
    dispatch({ type: 'start' })
    const op: MakeSplatOp = {
      name: state.name,
      driveKey,
      path,
      deviceKey,
    }
    try {
      await world.applyWorldOp(MakeSplatOpTypeID, MakeSplatOp.toBinary(op), '')
    } catch (err) {
      dispatch({ type: 'refused', message: errorMessage(err) })
      return
    }
    dispatch({ type: 'applied', runKey: 'flowgraph-run/' + state.name })
  }, [world, deviceKey, driveKey, path, state.name])

  // Approve the run while approving, then open it.
  const runKey =
    start.kind === 'approving' || start.kind === 'unapproved'
      ? start.runKey
      : ''
  const approving = start.kind === 'approving'
  useEffect(() => {
    if (!approving || !contents) return
    let current = true
    contents.setProcessBinding(runKey, FlowgraphRunTypeID, true).then(
      () => {
        if (!current) return
        dispatch({ type: 'approved' })
        navigateToObjects([runKey])
      },
      (err: unknown) => {
        if (current)
          dispatch({ type: 'unapproved', message: errorMessage(err) })
      },
    )
    return () => {
      current = false
    }
  }, [approving, contents, runKey, navigateToObjects])

  const handleOpenChange = useCallback(
    (open: boolean) => {
      if (!open) onClose()
    },
    [onClose],
  )
  const devicesReady =
    !!keys && !!cardDevices.value && !cardDevices.value.reading
  const canStart =
    canEdit && !!world && !!deviceKey && validSplatName(state.name)

  return (
    <Dialog open onOpenChange={handleOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Make a splat</DialogTitle>
          <DialogDescription>
            Trains a Gaussian splat from {getUnixFSBaseName(path)} on a Device
            with a graphics card. The run continues on that Device after this
            dialog closes.
          </DialogDescription>
        </DialogHeader>
        <MakeSplatBody
          state={state}
          deviceKeys={deviceKeys}
          devicesReady={devicesReady}
          cardKeys={cardKeys}
          devices={devices}
          deviceKey={deviceKey}
          nameId={nameId}
          dispatch={dispatch}
        />
        <DialogFooter>
          <Button size="sm" variant="ghost" onClick={onClose}>
            Close
          </Button>
          {start.kind === 'unapproved' ? (
            <Button size="sm" onClick={() => dispatch({ type: 'approve' })}>
              Retry
            </Button>
          ) : (
            canStart && (
              <Button size="sm" onClick={() => void handleStart()}>
                Start
              </Button>
            )
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** MakeSplatBody draws the Device list, the name and the start's progress. */
function MakeSplatBody({
  state,
  deviceKeys,
  devicesReady,
  cardKeys,
  devices,
  deviceKey,
  nameId,
  dispatch,
}: {
  state: MakeSplatState
  deviceKeys: Resource<string[]>
  devicesReady: boolean
  cardKeys: string[]
  devices: Record<string, CardDevice>
  deviceKey: string
  nameId: string
  dispatch: (action: MakeSplatAction) => void
}) {
  // Show the start alone once Start was pressed.
  const { start } = state
  if (start.kind === 'applying') {
    return <ViewerStatus state="waiting" what="Starting the capture" />
  }
  if (start.kind === 'approving' || start.kind === 'started') {
    return <ViewerStatus state="waiting" what="Approving the run" />
  }
  if (start.kind === 'unapproved') {
    return (
      <ViewerStatus
        state="failed"
        message={`The run was created but could not be approved: ${start.message}`}
      />
    )
  }

  // Before Start, draw the Device list's state, then the choice.
  if (deviceKeys.error) {
    return (
      <ViewerStatus
        state="failed"
        message={`Could not list Devices: ${deviceKeys.error.message}`}
        retry={deviceKeys.retry}
      />
    )
  }
  if (cardKeys.length === 0) {
    if (!devicesReady) {
      return (
        <ViewerStatus
          state="waiting"
          what="Looking for Devices with a graphics card"
        />
      )
    }
    return (
      <ViewerStatus
        state="empty"
        message="No Device in this Space offers a graphics card. Add a Device whose Forge Worker offers one, then open this again."
      />
    )
  }
  return (
    <div className="space-y-3">
      <fieldset className="space-y-1">
        <legend className="text-xs">Device</legend>
        {cardKeys.map((key) => (
          <label
            key={key}
            className="hover:bg-foreground/5 flex cursor-pointer items-center gap-2 rounded-md p-2 text-xs [@media(pointer:coarse)]:min-h-11"
          >
            <input
              type="radio"
              name="make-splat-device"
              value={key}
              checked={deviceKey === key}
              onChange={() => dispatch({ type: 'choose', key })}
            />
            <span className="flex-1">{devices[key].label}</span>
            <span className="text-foreground-alt">
              {devices[key].cards === 1
                ? '1 graphics card'
                : `${devices[key].cards} graphics cards`}
            </span>
          </label>
        ))}
        {!deviceKey && (
          <p className="text-foreground-alt text-xs">
            Choose a Device to start.
          </p>
        )}
      </fieldset>
      <div className="space-y-1">
        <label htmlFor={nameId} className="text-xs">
          Name
        </label>
        <Input
          id={nameId}
          value={state.name}
          onChange={(event) =>
            dispatch({ type: 'rename', name: event.target.value })
          }
        />
        {!validSplatName(state.name) && (
          <p className="text-foreground-alt text-xs">
            Name the splat, without a slash.
          </p>
        )}
      </div>
      {start.kind === 'refused' && (
        <p className="text-destructive text-xs" role="alert">
          {start.message}
        </p>
      )}
    </div>
  )
}

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}
