import { describe, expect, it } from 'vitest'

import {
  KconfigDomain,
  SymbolType,
  ValueOrigin,
  type SymbolEntry,
} from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'

import {
  checkValue,
  effectiveChange,
  indexSymbols,
  prerequisiteEdits,
  searchSymbols,
  setByLabel,
  shownValue,
  valueOptions,
} from './kconfig-symbols.js'

const linux = KconfigDomain.LINUX

// symbols is a small Linux catalog shaped like the Target Acceptance 1
// sources: WireGuard, the wireless stack and a range-checked integer.
const symbols = indexSymbols(
  {
    symbols: [
      {
        name: 'CONFIG_WIREGUARD',
        prompt: 'WireGuard secure network tunnel',
        type: SymbolType.TRISTATE,
      },
      {
        name: 'CONFIG_WIREGUARD_DEBUG',
        prompt: 'Debugging checks and verbose messages',
        type: SymbolType.BOOL,
      },
      {
        name: 'CONFIG_WIRELESS',
        prompt: 'Wireless',
        type: SymbolType.BOOL,
        effectiveValue: 'n',
      },
      {
        name: 'CONFIG_CFG80211',
        prompt: 'cfg80211 wireless configuration API',
        type: SymbolType.TRISTATE,
      },
      {
        name: 'CONFIG_NR_CPUS',
        prompt: 'Maximum number of CPUs',
        type: SymbolType.INT,
        hasRange: true,
        rangeMin: 2n,
        rangeMax: 512n,
      },
    ],
  },
  {
    symbolDeltas: [
      {
        name: 'CONFIG_WIRELESS',
        effectiveValue: 'y',
        effectiveOrigin: ValueOrigin.WORKSPACE_OVERRIDE,
      },
    ],
  },
)

describe('kconfig-symbols', () => {
  it('overlays the resolution on the catalog', () => {
    const wireless = symbols.get('CONFIG_WIRELESS')
    expect(wireless?.effectiveValue).toBe('y')
    expect(wireless?.prompt).toBe('Wireless')
    expect(setByLabel(wireless ?? {})).toBe('Workspace override (your change)')
  })

  it('ranks an exact name, then a name prefix, then a prompt match', () => {
    const names = (q: string) =>
      searchSymbols(symbols, linux, q, 10).matches.map((s) => s.name)
    expect(names('wireguard')).toEqual([
      'CONFIG_WIREGUARD',
      'CONFIG_WIREGUARD_DEBUG',
    ])
    expect(names('CONFIG_WIRELESS')[0]).toBe('CONFIG_WIRELESS')
    expect(names('wireless')).toEqual(['CONFIG_WIRELESS', 'CONFIG_CFG80211'])
    expect(names('wireguard debug')).toEqual(['CONFIG_WIREGUARD_DEBUG'])
    expect(names('  ')).toEqual([])
  })

  it('caps the matches and counts them all', () => {
    const r = searchSymbols(symbols, linux, 'config_', 2)
    expect(r.matches).toHaveLength(2)
    expect(r.total).toBe(5)
  })

  it('offers only the values the Worker allows', () => {
    const tri: SymbolEntry = { name: 'CONFIG_X', type: SymbolType.TRISTATE }
    expect(valueOptions(tri)).toEqual(['n', 'm', 'y'])
    expect(valueOptions({ ...tri, allowedValues: ['n', 'y'] })).toEqual([
      'n',
      'y',
    ])
    expect(valueOptions({ name: 'CONFIG_S', type: SymbolType.STRING })).toEqual(
      [],
    )
  })

  it('checks a typed value only for its form and range', () => {
    const cpus = symbols.get('CONFIG_NR_CPUS') ?? {}
    expect(checkValue(cpus, '64')).toBeNull()
    expect(checkValue(cpus, '1')).toMatch(/from 2 to 512/)
    expect(checkValue(cpus, '6.4')).toMatch(/whole number/)
    expect(checkValue({ type: SymbolType.HEX }, '0x1F')).toBeNull()
    expect(checkValue({ type: SymbolType.HEX }, '1F')).toMatch(/hex/)
  })

  it('shows a pending edit, a reset baseline, or the resolved value', () => {
    const entry: SymbolEntry = {
      name: 'CONFIG_WIREGUARD',
      effectiveValue: 'n',
      baselineValue: 'y',
    }
    expect(shownValue(entry, undefined)).toBe('n')
    expect(
      shownValue(entry, { symbolName: 'CONFIG_WIREGUARD', value: 'm' }),
    ).toBe('m')
    expect(
      shownValue(entry, { symbolName: 'CONFIG_WIREGUARD', reset: true }),
    ).toBe('y')
  })

  it('sets a blocked option with its unmet prerequisites as one batch', () => {
    const cfg: SymbolEntry = {
      name: 'CONFIG_CFG80211',
      blocked: true,
      prerequisites: [
        {
          symbolName: 'CONFIG_WIRELESS',
          currentValue: 'n',
          requiredValue: 'y',
          satisfied: false,
        },
        {
          symbolName: 'CONFIG_NET',
          currentValue: 'y',
          requiredValue: 'y',
          satisfied: true,
        },
      ],
    }
    expect(prerequisiteEdits(linux, cfg, 'm')).toEqual([
      { domain: linux, symbolName: 'CONFIG_WIRELESS', value: 'y' },
      { domain: linux, symbolName: 'CONFIG_CFG80211', value: 'm' },
    ])
  })
})

describe('effectiveChange', () => {
  it('drops requests that restate the baseline and keeps real changes', () => {
    // An imported defconfig line that matches the baseline is no change.
    expect(
      effectiveChange({
        name: 'BR2_TARGET_ROOTFS_SQUASHFS',
        baselineValue: 'y',
        requestedValue: 'y',
        effectiveValue: 'y',
      }),
    ).toBe(false)
    expect(
      effectiveChange({
        name: 'BR2_PACKAGE_WIREGUARD_TOOLS',
        baselineValue: 'n',
        requestedValue: 'y',
        effectiveValue: 'y',
      }),
    ).toBe(true)
    // A request the resolution could not honor shows as a change.
    expect(
      effectiveChange({
        name: 'WIREGUARD',
        baselineValue: 'n',
        requestedValue: 'y',
        effectiveValue: 'n',
      }),
    ).toBe(true)
    expect(
      effectiveChange({
        name: 'X',
        baselineValue: 'y',
        effectiveValue: 'y',
        blocked: true,
      }),
    ).toBe(true)
    // A change the Worker derived with no request still counts.
    expect(
      effectiveChange({ name: 'Y', baselineValue: '', effectiveValue: 'm' }),
    ).toBe(true)
  })
})
