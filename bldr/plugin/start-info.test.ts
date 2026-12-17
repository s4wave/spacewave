import { describe, expect, it } from 'vitest'

import { PluginHostSurface, PluginStartInfo } from './plugin.pb.js'
import { effectiveHostSurface } from './start-info.js'

describe('effectiveHostSurface', () => {
  it('resolves an omitted surface to web', () => {
    expect(effectiveHostSurface(undefined)).toBe(PluginHostSurface.WEB)
    expect(effectiveHostSurface({})).toBe(PluginHostSurface.WEB)
    expect(
      effectiveHostSurface({ hostSurface: PluginHostSurface.UNSPECIFIED }),
    ).toBe(PluginHostSurface.WEB)
  })

  it('keeps an explicit web or terminal surface', () => {
    expect(effectiveHostSurface({ hostSurface: PluginHostSurface.WEB })).toBe(
      PluginHostSurface.WEB,
    )
    expect(
      effectiveHostSurface({ hostSurface: PluginHostSurface.TERMINAL }),
    ).toBe(PluginHostSurface.TERMINAL)
  })

  it('survives the JSON start info a host passes to a worker', () => {
    // The surface travels in its own field and the instance key is untouched.
    const json = PluginStartInfo.toJsonString({
      instanceId: 'inst1',
      pluginId: 'colors',
      instanceKey: 'space-a',
      hostSurface: PluginHostSurface.TERMINAL,
    })
    const info = PluginStartInfo.fromJsonString(json)
    expect(effectiveHostSurface(info)).toBe(PluginHostSurface.TERMINAL)
    expect(info.instanceKey).toBe('space-a')

    // Start info from a host that omits the surface selects web.
    const omitted = PluginStartInfo.fromJsonString(
      PluginStartInfo.toJsonString({ instanceId: 'inst1', pluginId: 'colors' }),
    )
    expect(effectiveHostSurface(omitted)).toBe(PluginHostSurface.WEB)
  })
})
