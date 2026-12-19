import {
  DiagnosticCode,
  DiagnosticSeverity,
  KconfigDomain,
  SymbolType,
  ValueOrigin,
  type DomainCatalog,
  type DomainResolution,
  type KconfigEdit,
  type SourcePin,
} from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'
import {
  LayerRole,
  type LayerPlan,
  type ResolvedLayer,
  type SolveState,
} from '@go/github.com/s4wave/spacewave/os/workspace/authoring.pb.js'
import type {
  SkiffOSLayer,
  SkiffOSWorkspace,
} from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'

import {
  authoringReducer,
  initialAuthoring,
  type AuthoringEvent,
  type AuthoringModel,
} from './authoring-model.js'
import type { KconfigCatalogState } from './kconfig/KconfigEditor.js'

// The fixtures follow Acceptance 1 (intel/x64 and virt/qemu on SkiffOS):
// qemu's kernel fragment disables CONFIG_WIRELESS, which the base wifi
// fragment enabled, so CONFIG_CFG80211 is blocked; CONFIG_WIREGUARD is a
// tristate the person sets to m. The values are what a Worker would send;
// the view only draws them.

export const saved: SkiffOSWorkspace = {
  name: 'Lab VM',
  board: 'intel/x64',
  layers: [{ name: 'intel/x64' }, { name: 'virt/qemu' }],
  skiffosSourceKey: 'git/skiffos',
  skiffosRevision: '0123456789abcdef0123456789abcdef01234567',
  draftRevision: 4n,
}

// linuxPin is a final Linux evaluation with the board's cross toolchain;
// previewPin is one a Worker ran without it.
export const linuxPin: SourcePin = {
  sourceId: 'linux',
  revision: '6.12.4',
  arch: 'x86_64',
}
export const previewPin: SourcePin = { ...linuxPin, sourceId: 'linux-preview' }

export const linuxCatalog: DomainCatalog = {
  domain: KconfigDomain.LINUX,
  sourcePin: linuxPin,
  menus: [
    {
      id: 'net',
      title: 'Networking support',
      isMenu: true,
      visible: true,
      childIds: ['wireless', 'cfg80211', 'wireguard'],
    },
    {
      id: 'wireless',
      parentId: 'net',
      symbolName: 'CONFIG_WIRELESS',
      visible: true,
    },
    {
      id: 'cfg80211',
      parentId: 'net',
      symbolName: 'CONFIG_CFG80211',
      visible: true,
    },
    {
      id: 'wireguard',
      parentId: 'net',
      symbolName: 'CONFIG_WIREGUARD',
      visible: true,
    },
  ],
  symbols: [
    {
      name: 'CONFIG_WIRELESS',
      prompt: 'Wireless',
      type: SymbolType.BOOL,
      visible: true,
      changeable: true,
      effectiveValue: 'n',
      baselineValue: 'n',
      shadowed: true,
      assignments: [
        {
          layerName: 'base/pre',
          filePath: 'configs-base/pre/kernel/wifi',
          lineNumber: 1,
          origin: ValueOrigin.BASE_PRE,
          value: 'y',
          shadowed: true,
          shadowedByLayer: 'virt/qemu',
        },
        {
          layerName: 'virt/qemu',
          filePath: 'configs/virt/qemu/kernel/qemu',
          lineNumber: 7,
          origin: ValueOrigin.LAYER,
          explicitDisable: true,
        },
      ],
    },
    {
      name: 'CONFIG_CFG80211',
      prompt: 'cfg80211 wireless configuration API',
      type: SymbolType.TRISTATE,
      visible: true,
      changeable: false,
      effectiveValue: 'n',
      blocked: true,
      dependsExpr: 'WIRELESS',
      blockingExpr: 'WIRELESS',
      prerequisites: [
        {
          symbolName: 'CONFIG_WIRELESS',
          currentValue: 'n',
          requiredValue: 'y',
          satisfied: false,
          prompt: 'Wireless',
        },
      ],
    },
    {
      name: 'CONFIG_WIREGUARD',
      prompt: 'WireGuard secure network tunnel',
      type: SymbolType.TRISTATE,
      visible: true,
      changeable: true,
      effectiveValue: 'n',
      baselineValue: 'n',
    },
  ],
}

export const buildrootCatalog: DomainCatalog = {
  domain: KconfigDomain.BUILDROOT,
  menus: [],
  symbols: [
    {
      name: 'BR2_PACKAGE_JQ',
      prompt: 'jq',
      type: SymbolType.BOOL,
      visible: true,
      changeable: true,
      effectiveValue: 'n',
    },
  ],
}

const linuxResolution = (
  rev: bigint,
  verified: boolean,
  sourcePin: SourcePin = linuxPin,
): DomainResolution => ({
  domain: KconfigDomain.LINUX,
  draftRevision: rev,
  sourcePin,
  roundtripVerified: verified,
  minimalFragment: 'CONFIG_WIREGUARD=m\n',
  fragmentTargetPath: 'kernel/override',
  changedSymbols: [
    {
      name: 'CONFIG_WIREGUARD',
      effectiveValue: 'm',
      effectiveOrigin: ValueOrigin.WORKSPACE_OVERRIDE,
    },
    {
      name: 'CONFIG_DST_CACHE',
      effectiveValue: 'y',
      effectiveOrigin: ValueOrigin.SELECTED,
      selectedBy: ['CONFIG_WIREGUARD'],
      transitiveChange: true,
    },
  ],
})

export const resolved = (
  rev: bigint,
  canSave: boolean,
  pin: SourcePin = linuxPin,
): SolveState => ({
  draftRevision: rev,
  state: {
    case: 'resolved',
    value: { canSave, linux: linuxResolution(rev, canSave, pin) },
  },
})

export const wireguard: KconfigEdit = {
  domain: KconfigDomain.LINUX,
  symbolName: 'CONFIG_WIREGUARD',
  value: 'm',
}

// model runs events through the real reducer from the saved fixture.
export function model(...events: AuthoringEvent[]): AuthoringModel {
  let m = authoringReducer(initialAuthoring(), {
    type: 'saved',
    workspace: saved,
  })
  m = authoringReducer(m, {
    type: 'state',
    state: { layerPlan: previewPlan(saved.board ?? '', saved.layers ?? []) },
  })
  for (const e of events) m = authoringReducer(m, e)
  return m
}

// layerDeps is the fixture source's layers and their dependencies, with a
// cycle between loop/a and loop/b.
const layerDeps: Record<string, string[]> = {
  'intel/x64': [],
  'virt/qemu': ['util/kernel'],
  'util/kernel': [],
  'pi/4': ['pi/common'],
  'pi/common': ['util/kernel'],
  'apps/docker': ['util/kernel'],
  'loop/a': ['loop/b'],
  'loop/b': ['loop/a'],
}

/** available is the fixture source's layers as ImportProject lists them. */
export const available: ResolvedLayer[] = Object.entries(layerDeps).map(
  ([name, deps]) => ({
    name,
    directDependencies: deps,
    description: name === 'apps/docker' ? 'Docker engine and tools' : '',
  }),
)

/**
 * previewPlan is the merge order a Worker would send for a board and
 * layers: each layer after its dependencies, blocked by a cycle or a layer
 * the source lacks.
 */
export function previewPlan(board: string, layers: SkiffOSLayer[]): LayerPlan {
  const requested = [board, ...layers.map((l) => l.name ?? '')].filter(
    (n, i, all) => n && all.indexOf(n) === i,
  )
  const order: string[] = []
  const requiredBy: Record<string, string[]> = {}
  const diagnostics: LayerPlan['diagnostics'] = []
  const visit = (name: string, path: string[]) => {
    if (path.includes(name)) {
      diagnostics.push({
        severity: DiagnosticSeverity.ERROR,
        code: DiagnosticCode.DEPENDENCY_CYCLE,
        layerName: name,
        message: `layer cycle: ${[...path, name].join(' -> ')}`,
      })
      return
    }
    if (order.includes(name)) return
    const deps = layerDeps[name]
    if (!deps) {
      diagnostics.push({
        severity: DiagnosticSeverity.ERROR,
        code: DiagnosticCode.MISSING_LAYER,
        layerName: name,
        message: `layer ${name} is not in the source`,
      })
      return
    }
    for (const dep of deps) {
      ;(requiredBy[dep] ??= []).push(name)
      visit(dep, [...path, name])
    }
    if (!order.includes(name)) order.push(name)
  }
  for (const name of requested) visit(name, [])
  const requestedSet = new Set(requested)
  return {
    requestedLayers: requested,
    effectiveLayers: order.map((name, effectiveOrder) => ({
      name,
      effectiveOrder,
      role: requestedSet.has(name) ? LayerRole.REQUESTED : LayerRole.DEPENDENCY,
      requiredBy: requiredBy[name] ?? [],
      directDependencies: layerDeps[name] ?? [],
    })),
    diagnostics,
    blocked: diagnostics.length > 0,
    planDigest: order.join(','),
  }
}

export const loaded = (catalog: DomainCatalog): KconfigCatalogState => ({
  state: 'loaded',
  catalog,
})
