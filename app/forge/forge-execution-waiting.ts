import type { Waiting } from '@go/github.com/s4wave/spacewave/forge/target/target.pb.js'

// waitingText says what blocks the Execution, in the words spacewave forge
// prints, or null when nothing does.
export function waitingText(waiting: Waiting | undefined): string | null {
  const reason = waiting?.reason
  switch (reason?.case) {
    case 'pluginId':
      return `Waiting for plugin ${reason.value} to load`
    case 'capacity': {
      const count = reason.value.request?.cards?.count ?? 0
      const what =
        count === 1
          ? 'a graphics card'
          : count > 1
            ? `${count} graphics cards`
            : 'CPU and memory'
      return `Waiting for ${what} on ${reason.value.workerObjectKey ?? ''}`
    }
  }
  return null
}
