import { useEffect, useReducer, useRef, useState } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { Camera } from '@s4wave/sdk/camera/camera.pb.js'
import { CameraTypeID } from '@s4wave/sdk/camera/camera_typeid.pb.js'
import { Device } from '@s4wave/sdk/device/device.pb.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import {
  CreateSpatialTagOp,
  SpatialTag,
  SpatialTagFamily,
} from '@s4wave/sdk/scene/scene.pb.js'
import {
  CreateSpatialTagOpTypeID,
  SpatialTagTypeID,
} from '@s4wave/sdk/scene/scene_typeid.pb.js'
import { messageDecoder } from '@s4wave/sdk/world/entity-set.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { entitySetRows, useEntitySet } from '@s4wave/web/hooks/useEntitySet.js'

const cameraDecoder = messageDecoder(Camera)
const deviceDecoder = messageDecoder(Device)
const tagDecoder = messageDecoder(SpatialTag)

// tagFamilies are the families a person can print, most common first, with
// the names the AprilTag library gives them.
const tagFamilies: readonly [SpatialTagFamily, string][] = [
  [SpatialTagFamily.TAG36H11, 'tag36h11'],
  [SpatialTagFamily.TAG25H9, 'tag25h9'],
  [SpatialTagFamily.TAG16H5, 'tag16h5'],
  [SpatialTagFamily.TAG_STANDARD41H12, 'tagStandard41h12'],
]

// tagLabel is a tag's family and number, as printed under it.
export function tagLabel(tag: SpatialTag): string {
  const family = tagFamilies.find(([f]) => f === tag.family)?.[1] ?? 'tag'
  return `${family} #${tag.tagId ?? 0}`
}

// PlacePickerProps are the World to list, the Scene a new tag is made for,
// the objects already placed, and where to report the pick.
export interface PlacePickerProps {
  worldState: Resource<IWorldState>
  sceneKey: string
  placed: ReadonlySet<string>
  onPick: (objectKey: string) => void
}

// PlacePicker lists the objects a person can place in a Scene: the Space's
// tags, Cameras and Devices not yet placed, kept current while it is open.
// New tag makes a tag to place.
export function PlacePicker({
  worldState,
  sceneKey,
  placed,
  onPick,
}: PlacePickerProps) {
  const [making, setMaking] = useState(false)
  const tags = useEntitySet(
    worldState,
    { case: 'type', typeId: SpatialTagTypeID },
    tagDecoder,
  )
  const cameras = useEntitySet(
    worldState,
    { case: 'type', typeId: CameraTypeID },
    cameraDecoder,
  )
  const devices = useEntitySet(
    worldState,
    { case: 'type', typeId: DeviceTypeID },
    deviceDecoder,
  )
  if (making) {
    return (
      <NewTagForm
        world={worldState.value}
        sceneKey={sceneKey}
        onCreated={onPick}
        onCancel={() => setMaking(false)}
      />
    )
  }
  const error = tags.error ?? cameras.error ?? devices.error
  if (error) {
    return (
      <p role="alert" className="text-destructive text-sm">
        Could not list what to place: {error.message}
      </p>
    )
  }
  if (!tags.value || !cameras.value || !devices.value) {
    return (
      <p className="text-foreground-alt text-sm">Finding things to place</p>
    )
  }
  const rows = [
    ...entitySetRows(tags.value).map((r) => ({
      objectKey: r.objectKey,
      label: tagLabel(r.value),
      kind: 'Tag',
    })),
    ...entitySetRows(cameras.value).map((r) => ({
      objectKey: r.objectKey,
      label: r.value.name || r.objectKey,
      kind: 'Camera',
    })),
    ...entitySetRows(devices.value).map((r) => ({
      objectKey: r.objectKey,
      label: r.value.label || r.objectKey,
      kind: 'Device',
    })),
  ].filter((row) => !placed.has(row.objectKey))
  return (
    <ul aria-label="Things to place" className="flex flex-col gap-1 text-sm">
      <li>
        <button
          type="button"
          className="hover:bg-background-secondary w-full rounded px-2 py-1 text-left"
          onClick={() => setMaking(true)}
        >
          New tag
        </button>
      </li>
      {rows.map((row) => (
        <li key={row.objectKey}>
          <button
            type="button"
            className="hover:bg-background-secondary flex w-full justify-between gap-2 rounded px-2 py-1 text-left"
            onClick={() => onPick(row.objectKey)}
          >
            <span>{row.label}</span>
            <span className="text-foreground-alt">{row.kind}</span>
          </button>
        </li>
      ))}
    </ul>
  )
}

// CreateState is the new tag's write: being edited, being written, or
// refused with the reason.
type CreateState =
  | { kind: 'editing' }
  | { kind: 'saving' }
  | { kind: 'failed'; message: string }

// CreateEvent moves the write: started, or refused.
type CreateEvent = { type: 'save' } | { type: 'failed'; message: string }

// reduceCreate is the new tag's write as a state machine. A refused write
// returns to the form with its reason, where Create tries again.
function reduceCreate(_: CreateState, event: CreateEvent): CreateState {
  return event.type === 'save'
    ? { kind: 'saving' }
    : { kind: 'failed', message: event.message }
}

// NewTagForm asks for a printed tag's family, number and size, creates the
// tag, and hands its key on to be placed.
function NewTagForm({
  world,
  sceneKey,
  onCreated,
  onCancel,
}: {
  world: IWorldState | null | undefined
  sceneKey: string
  onCreated: (objectKey: string) => void
  onCancel: () => void
}) {
  const [family, setFamily] = useState(tagFamilies[0][0])
  const [number, setNumber] = useState('')
  const [millimeters, setMillimeters] = useState('')
  const [save, dispatch] = useReducer(reduceCreate, { kind: 'editing' })
  // open is false once the picker closes, by Place or by losing the write
  // role: a tag whose write ends after that is made but not placed, and
  // the list offers it next time.
  const open = useRef(false)
  useEffect(() => {
    open.current = true
    return () => {
      open.current = false
    }
  }, [])
  const tagId = Number(number)
  const size = Number(millimeters) / 1000
  const valid =
    number !== '' && Number.isInteger(tagId) && tagId >= 0 && size > 0
  const create = () => {
    if (!world || !valid) return
    dispatch({ type: 'save' })
    const objectKey = `${sceneKey}/tag/${crypto.randomUUID()}`
    const op = CreateSpatialTagOp.create({
      objectKey,
      family,
      tagId,
      size,
      timestamp: new Date(),
    })
    world
      .applyWorldOp(
        CreateSpatialTagOpTypeID,
        CreateSpatialTagOp.toBinary(op),
        '',
      )
      .then(
        () => {
          if (open.current) onCreated(objectKey)
        },
        (err: unknown) => {
          if (!open.current) return
          dispatch({
            type: 'failed',
            message: err instanceof Error ? err.message : String(err),
          })
        },
      )
  }
  if (save.kind === 'saving') {
    return <p className="text-foreground-alt text-sm">Creating the tag</p>
  }
  return (
    <form
      aria-label="New tag"
      className="flex flex-col gap-2 text-sm"
      onSubmit={(event) => {
        event.preventDefault()
        create()
      }}
    >
      <label className="flex justify-between gap-2">
        Family
        <select
          value={family}
          onChange={(event) =>
            setFamily(Number(event.target.value) as SpatialTagFamily)
          }
        >
          {tagFamilies.map(([value, name]) => (
            <option key={value} value={value}>
              {name}
            </option>
          ))}
        </select>
      </label>
      <label className="flex justify-between gap-2">
        Number
        <input
          type="number"
          min={0}
          step={1}
          value={number}
          onChange={(event) => setNumber(event.target.value)}
        />
      </label>
      <label className="flex justify-between gap-2">
        Black square edge, mm
        <input
          type="number"
          min={1}
          step="any"
          value={millimeters}
          onChange={(event) => setMillimeters(event.target.value)}
        />
      </label>
      {save.kind === 'failed' ? (
        <p role="alert" className="text-destructive">
          Could not create the tag: {save.message}
        </p>
      ) : null}
      <div className="flex gap-2">
        <button type="submit" className="underline" disabled={!valid}>
          {save.kind === 'failed' ? 'Try again' : 'Create and place'}
        </button>
        <button type="button" className="underline" onClick={onCancel}>
          Cancel
        </button>
      </div>
    </form>
  )
}
