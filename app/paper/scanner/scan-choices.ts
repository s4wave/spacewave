import {
  ColorMode,
  type Scanner,
  Source,
} from '@go/github.com/s4wave/spacewave/paper/scanner/scanner.pb.js'

/** ScanChoices are a person's choices for the next scan. */
export interface ScanChoices {
  source: Source
  colorMode: ColorMode
  size: 'letter' | 'a4'
}

/**
 * fitScanChoices keeps each choice the scanner can do and takes the scanner's
 * first in place of the rest, as for a scanner that has only a feeder. A
 * scanner that did not list its sources yet changes nothing.
 */
export function fitScanChoices(
  choices: ScanChoices,
  scanner?: Scanner,
): ScanChoices {
  // The protocol leaves the first value of an enum out as its zero.
  const sources = scanner?.sources ?? []
  const abilities =
    sources.find((s) => (s.source ?? Source.GLASS) === choices.source) ??
    sources[0]
  if (!abilities) return choices
  const modes = abilities.colorModes ?? []
  return {
    ...choices,
    source: abilities.source ?? Source.GLASS,
    colorMode: modes.includes(choices.colorMode)
      ? choices.colorMode
      : (modes[0] ?? choices.colorMode),
  }
}
