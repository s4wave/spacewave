import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { Camera } from '@s4wave/sdk/camera/camera.pb.js'
import { CameraTypeID } from '@s4wave/sdk/camera/camera_typeid.pb.js'
import { Device } from '@s4wave/sdk/device/device.pb.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import { messageDecoder } from '@s4wave/sdk/world/entity-set.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { entitySetRows, useEntitySet } from '@s4wave/web/hooks/useEntitySet.js'

const cameraDecoder = messageDecoder(Camera)
const deviceDecoder = messageDecoder(Device)

// PlacePickerProps are the World to list and where to report the pick.
export interface PlacePickerProps {
  worldState: Resource<IWorldState>
  onPick: (objectKey: string) => void
}

// PlacePicker lists the objects a person can place in a Scene: the Space's
// Cameras and Devices, kept current while it is open.
export function PlacePicker({ worldState, onPick }: PlacePickerProps) {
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
  const error = cameras.error ?? devices.error
  if (error) {
    return (
      <p role="alert" className="text-destructive text-sm">
        Could not list what to place: {error.message}
      </p>
    )
  }
  if (!cameras.value || !devices.value) {
    return (
      <p className="text-foreground-alt text-sm">Finding things to place</p>
    )
  }
  const rows = [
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
  ]
  if (rows.length === 0) {
    return (
      <p className="text-foreground-alt text-sm">
        This Space has no Cameras or Devices to place.
      </p>
    )
  }
  return (
    <ul aria-label="Things to place" className="flex flex-col gap-1 text-sm">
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
