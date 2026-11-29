// The graph layer's layout worker: it ticks the force layout while it moves
// and posts the positions after each run of ticks, then stops once the
// layout settles, using no CPU until the next request. graph-layout.ts
// describes the messages.

import {
  GraphLayout,
  type LayoutRequest,
  type LayoutTick,
} from './graph-layout.js'

// runMillis is how long one run ticks before posting, about one frame.
const runMillis = 12

const layout = new GraphLayout()
// spare holds the buffers the viewer handed back, for the next post.
const spare: { nodes: Float32Array; links: Float32Array }[] = []
let timer: ReturnType<typeof setTimeout> | null = null

self.onmessage = (event: MessageEvent<LayoutRequest>) => {
  const request = event.data
  switch (request.type) {
    case 'update':
      layout.apply(request)
      break
    case 'drag':
      layout.drag(request.active)
      break
    case 'return':
      spare.push({ nodes: request.nodes, links: request.links })
      return
  }
  timer ??= setTimeout(run, 0)
}

// run ticks for about a frame, posts the positions, and runs again until
// the layout settles.
function run() {
  timer = null
  const until = performance.now() + runMillis
  do layout.step()
  while (!layout.settled && performance.now() < until)
  post()
  if (!layout.settled) timer = setTimeout(run, 0)
}

// post writes the positions into a spare pair of buffers of the current
// capacities, or new ones, and transfers them.
function post() {
  const nodeLength = layout.nodeCapacity * 3
  const linkLength = layout.linkCapacity * 6
  let buffers = spare.pop()
  while (
    buffers &&
    (buffers.nodes.length !== nodeLength || buffers.links.length !== linkLength)
  ) {
    buffers = spare.pop()
  }
  const nodes = buffers?.nodes ?? new Float32Array(nodeLength)
  const links = buffers?.links ?? new Float32Array(linkLength)
  layout.write(nodes, links)
  const tick: LayoutTick = {
    type: 'tick',
    nodes,
    links,
    settled: layout.settled,
  }
  self.postMessage(tick, { transfer: [nodes.buffer, links.buffer] })
}
