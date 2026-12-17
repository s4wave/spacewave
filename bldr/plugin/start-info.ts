import { PluginHostSurface, type PluginStartInfo } from './plugin.pb.js'

/**
 * effectiveHostSurface returns the surface the host started the plugin for.
 * A host that omits the field sends PLUGIN_HOST_SURFACE_UNSPECIFIED, which
 * selects the web surface, so a bundle that checks the result needs no other
 * default.
 */
export function effectiveHostSurface(
  startInfo: Pick<PluginStartInfo, 'hostSurface'> | null | undefined,
): PluginHostSurface {
  const surface = startInfo?.hostSurface ?? PluginHostSurface.UNSPECIFIED
  return surface === PluginHostSurface.UNSPECIFIED
    ? PluginHostSurface.WEB
    : surface
}
