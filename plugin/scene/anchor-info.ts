import {
  GeodeticAnchorSource,
  type GeodeticAnchor,
} from '@s4wave/sdk/scene/scene.pb.js'

// AnchorSummary is the human-readable accuracy and provenance of a
// GeodeticAnchor. Older anchors written before these fields existed read as
// unknown for both accuracy and source.
export interface AnchorSummary {
  readonly accuracyKnown: boolean
  readonly accuracyMeters: number | null
  readonly accuracyLabel: string
  readonly source: GeodeticAnchorSource
  readonly sourceLabel: string
}

// anchorAccuracyMeters returns the anchor's finite positive accuracy in
// meters, or null when unset or invalid (including older anchors).
export function anchorAccuracyMeters(
  anchor: GeodeticAnchor | null | undefined,
): number | null {
  const value = anchor?.accuracyMeters
  if (typeof value !== 'number' || !Number.isFinite(value) || value <= 0) {
    return null
  }
  return value
}

// formatAccuracyMeters formats a positive horizontal uncertainty radius in
// meters with concise units.
export function formatAccuracyMeters(meters: number): string {
  if (meters >= 1000) {
    return `±${trimNumber(meters / 1000, 2)} km`
  }
  const decimals = meters >= 10 ? 1 : meters >= 1 ? 2 : 3
  return `±${trimNumber(meters, decimals)} m`
}

// anchorSourceLabel returns a concise label for how an anchor's coordinates
// were obtained.
export function anchorSourceLabel(
  source: GeodeticAnchorSource | undefined,
): string {
  switch (source) {
    case GeodeticAnchorSource.MEASURED:
      return 'Measured'
    case GeodeticAnchorSource.TYPED:
      return 'Typed in'
    default:
      return 'Unknown'
  }
}

// describeAnchor summarizes an anchor's accuracy and source for display.
export function describeAnchor(
  anchor: GeodeticAnchor | null | undefined,
): AnchorSummary {
  const accuracyMeters = anchorAccuracyMeters(anchor)
  const source = anchor?.source ?? GeodeticAnchorSource.UNKNOWN
  return {
    accuracyKnown: accuracyMeters !== null,
    accuracyMeters,
    accuracyLabel:
      accuracyMeters !== null
        ? formatAccuracyMeters(accuracyMeters)
        : 'Unknown',
    source,
    sourceLabel: anchorSourceLabel(source),
  }
}

function trimNumber(value: number, maxDecimals: number): string {
  return value.toFixed(maxDecimals).replace(/\.?0+$/, '')
}
