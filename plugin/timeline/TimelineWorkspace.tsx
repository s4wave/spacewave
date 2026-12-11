import {
  useCallback,
  useEffect,
  useMemo,
  useState,
  useSyncExternalStore,
  type ReactNode,
} from 'react'

import type { Timeline } from '@s4wave/sdk/timeline/timeline.pb.js'
import { useStateAtom, useStateNamespace } from '@s4wave/web/state/persist.js'

import { PlayheadClock, type FrameScheduler } from './playhead-clock.js'
import { buildTimelineModel } from './timeline-model.js'
import type { TransportPress } from './timeline-run.js'
import { TimelineTransport } from './timeline-transport.js'
import { TrackLanes } from './TrackLanes.js'
import { TransportBar } from './TransportBar.js'

// TimelineWorkspace runs and draws one Timeline: the transport bar over the
// ruler and lanes, and the Scene preview beside them when scenePane is set and
// the Scene toggle is on. The run follows TimelineRun.tla in a
// TimelineTransport; the workspace renders when the run changes state, never
// per display frame. frames replaces the browser's frame clock in tests.
export function TimelineWorkspace({
  timeline,
  scenePane,
  frames,
}: {
  timeline: Timeline
  scenePane?: ReactNode
  frames?: FrameScheduler
}) {
  const model = useMemo(() => buildTimelineModel(timeline), [timeline])
  const [transport] = useState(
    () => new TimelineTransport(model, new PlayheadClock(frames)),
  )
  const run = useSyncExternalStore(transport.subscribe, transport.getRun)
  const ns = useStateNamespace(['timeline'])
  const [beats, setBeats] = useStateAtom(ns, 'beats', true)
  const [scene, setScene] = useStateAtom(ns, 'scene-split', false)

  // Hand an edited Timeline to the running transport, and stop its frame loop
  // when the workspace goes away.
  useEffect(() => transport.setModel(model), [transport, model])
  useEffect(() => () => transport.dispose(), [transport])

  // Disable the presses this Timeline cannot take, saying why.
  const blocked = useMemo(() => {
    const out: Partial<Record<TransportPress, string>> = {}
    if (model.durationNs <= 0) {
      out.simulate = 'Add clips or segments to run this Timeline'
      out.arm = out.simulate
    } else if (!timeline.safetyBounds) {
      out.arm = 'Set safety bounds before arming'
    }
    return out
  }, [model.durationNs, timeline.safetyBounds])

  const onPress = useCallback(
    (press: TransportPress) => {
      transport.press(press)
    },
    [transport],
  )
  const showScene = scenePane !== undefined && scene

  return (
    <div className="bg-background flex h-full min-h-0 w-full flex-col">
      <TransportBar
        clock={transport.clock}
        run={run}
        timebase={timeline.timebase}
        blocked={blocked}
        onPress={onPress}
        beats={model.beats.length > 0 ? beats : null}
        onBeats={() => setBeats(!beats)}
        scene={scenePane !== undefined ? scene : null}
        onScene={() => setScene(!scene)}
      />
      <div className="flex min-h-0 flex-1">
        <div className="flex min-h-0 min-w-0 flex-1 flex-col">
          <TrackLanes
            model={model}
            timebase={timeline.timebase}
            clock={transport.clock}
            beats={beats}
          />
        </div>
        {showScene && (
          <div
            aria-label="Scene preview"
            className="border-border flex min-h-0 w-2/5 min-w-64 flex-col border-l"
          >
            {scenePane}
          </div>
        )}
      </div>
    </div>
  )
}
