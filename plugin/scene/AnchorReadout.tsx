import type { GeodeticAnchor } from '@s4wave/sdk/scene/scene.pb.js'

import { describeAnchor } from './anchor-info.js'

// AnchorReadout shows the root frame's anchor accuracy and provenance when
// zoomed out on the globe. Older anchors without recorded accuracy or source
// display unknown for both.
export function AnchorReadout({ anchor }: { anchor: GeodeticAnchor }) {
  const summary = describeAnchor(anchor)
  return (
    <div
      data-testid="anchor-zoom-readout"
      aria-label="Anchor"
      className="bg-background/90 pointer-events-auto absolute top-3 left-3 z-10 rounded border px-2.5 py-1.5 text-xs shadow-sm"
    >
      <div className="font-medium">Anchor</div>
      <dl className="text-foreground-alt mt-0.5 flex flex-wrap gap-x-3 gap-y-0.5">
        <div className="flex gap-1">
          <dt>Accuracy</dt>
          <dd
            data-testid="anchor-accuracy"
            className="text-foreground font-mono"
          >
            {summary.accuracyLabel}
          </dd>
        </div>
        <div className="flex gap-1">
          <dt>Source</dt>
          <dd data-testid="anchor-source" className="text-foreground">
            {summary.sourceLabel}
          </dd>
        </div>
      </dl>
    </div>
  )
}
