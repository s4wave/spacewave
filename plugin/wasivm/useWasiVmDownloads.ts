import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import type { WasiVmHandle } from '@s4wave/sdk/vm/wasivm.js'
import { WasiVmDownloads } from '@s4wave/sdk/vm/wasivm.pb.js'

// useWasiVmDownloads watches what the VM's run has downloaded for its root
// filesystem, starting again for each run. The result is undefined until the
// run's first report and after the run ends.
export function useWasiVmDownloads(
  handleResource: Resource<WasiVmHandle>,
  runGeneration: bigint,
): WasiVmDownloads | undefined {
  return (
    useStreamingResource(
      handleResource,
      (handle: WasiVmHandle, signal: AbortSignal) =>
        handle.watchDownloads(signal),
      [runGeneration],
      { equals: WasiVmDownloads.equals },
    ).value ?? undefined
  )
}
