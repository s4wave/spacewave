import {
  ColorMode,
  type Scanner,
  Source,
} from '@go/github.com/s4wave/spacewave/paper/scanner/scanner.pb.js'
import { SegmentedControl } from '@s4wave/web/ui/SegmentedControl.js'

import type { ScanChoices } from './scan-choices.js'

// feederLabels name the feeder's sources by the sides they scan.
const feederLabels: Partial<Record<Source, string>> = {
  [Source.FEEDER]: 'One-sided',
  [Source.FEEDER_TWO_SIDED]: 'Two-sided',
}

const colorOptions = [
  { value: ColorMode.GRAY, label: 'Gray' },
  { value: ColorMode.COLOR, label: 'Color' },
]

const sizeOptions = [
  { value: 'letter', label: 'Letter' },
  { value: 'a4', label: 'A4' },
] as const

/** ScanControlsProps are the scanner's abilities and a person's choices. */
interface ScanControlsProps {
  scanner: Scanner
  choices: ScanChoices
  // disabled is set while a scan runs with the choices.
  disabled: boolean
  onChoices: (change: Partial<ScanChoices>) => void
}

/** ScanControls offers each choice that the scanner leaves open. */
export function ScanControls({
  scanner,
  choices,
  disabled,
  onChoices,
}: ScanControlsProps) {
  // The feeder is one source to a person, whichever sides it scans.
  const sources = scanner.sources?.map((s) => s.source ?? Source.GLASS) ?? []
  const feeders = sources.filter((source) => source !== Source.GLASS)
  const fed = choices.source !== Source.GLASS
  const colorModes = scanner.sources?.find(
    (s) => (s.source ?? Source.GLASS) === choices.source,
  )?.colorModes
  return (
    <div className="viewer-inset-x border-foreground/8 flex shrink-0 flex-wrap items-center gap-2 border-b py-2">
      {feeders.length !== 0 && feeders.length !== sources.length && (
        <SegmentedControl
          label="Source"
          className="w-36"
          disabled={disabled}
          options={[
            { value: Source.GLASS, label: 'Glass' },
            { value: feeders[0], label: 'Feeder' },
          ]}
          value={fed ? feeders[0] : Source.GLASS}
          onChange={(source) => onChoices({ source })}
        />
      )}
      {colorModes && colorModes.length > 1 && (
        <SegmentedControl
          label="Color"
          className="w-32"
          disabled={disabled}
          options={colorOptions}
          value={choices.colorMode}
          onChange={(colorMode) => onChoices({ colorMode })}
        />
      )}
      <SegmentedControl
        label="Paper"
        className="w-32"
        disabled={disabled}
        options={sizeOptions}
        value={choices.size}
        onChange={(size) => onChoices({ size })}
      />
      {fed && feeders.length > 1 && (
        <SegmentedControl
          label="Sides"
          className="w-44"
          disabled={disabled}
          options={feeders.map((value) => ({
            value,
            label: feederLabels[value],
          }))}
          value={choices.source}
          onChange={(source) => onChoices({ source })}
        />
      )}
    </div>
  )
}
