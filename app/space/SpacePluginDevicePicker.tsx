import { useMemo } from 'react'
import { LuMonitor } from 'react-icons/lu'

import {
  partitionBuildDevices,
  type BuildDeviceChoice,
} from './space-plugin-devices.js'
import {
  SpacePluginPicker,
  type PluginPickerWords,
} from './SpacePluginPicker.js'

const words: PluginPickerWords = {
  filter: 'Filter build devices',
  one: 'device',
  many: 'devices',
  hidden: 'other',
  empty: 'No build devices ready in this Space.',
}

export interface SpacePluginDevicePickerProps {
  label: string
  value: string
  devices: readonly BuildDeviceChoice[]
  placeholder: string
  disabled: boolean
  onChange: (value: string) => void
}

/**
 * SpacePluginDevicePicker lets a person search and pick a build device by its
 * label or key. Devices without a selectable forge-worker capability stay
 * hidden unless toggled on.
 */
export function SpacePluginDevicePicker({
  devices,
  ...props
}: SpacePluginDevicePickerProps) {
  const { ready, other } = useMemo(
    () => partitionBuildDevices(devices),
    [devices],
  )
  return (
    <SpacePluginPicker
      {...props}
      shown={ready}
      hidden={other}
      words={words}
      icon={LuMonitor}
    />
  )
}
