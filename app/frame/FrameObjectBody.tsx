import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { LoadingCard } from '@s4wave/web/ui/loading/LoadingCard.js'

import { FrameView } from './FrameView.js'
import type { FrameObjectState } from './frame-object-state.js'
import type { FrameSource } from './play-frames.js'

/** FrameObjectBody shows the frame track or the state that keeps it from opening. */
export function FrameObjectBody({
  view,
  source,
  label,
  onOpenFlowgraph,
}: {
  view: FrameObjectState
  source?: FrameSource
  label: string
  onOpenFlowgraph?: () => void
}) {
  switch (view.body) {
    case 'status':
      return <ViewerStatus {...view.status} />
    case 'offline':
      return (
        <div className="relative flex min-h-0 flex-1 items-center justify-center bg-black">
          <LoadingCard
            className="w-full max-w-sm"
            view={{
              state: 'active',
              title: view.device?.label
                ? `${view.device.label} is offline`
                : 'The Device is offline',
              detail: 'The picture returns when the Device reconnects.',
            }}
          />
        </div>
      )
    case 'picture':
      return (
        <FrameView
          key={view.device?.peerId}
          source={source}
          label={`${view.name || label} picture`}
          device={view.device?.label}
          onOpenFlowgraph={onOpenFlowgraph}
        />
      )
  }
}
