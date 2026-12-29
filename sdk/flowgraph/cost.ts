import {
  FlowgraphEffectKind,
  type FlowgraphNode,
  type FlowgraphRequirements,
  type FlowgraphStep,
} from './flowgraph.pb.js'

const LLM_TRANSFORM_CONFIG_ID = 'space-exec/llm-transform'
const SPEND_OUTPUT_NAME = 'spend'

export type NodeCostKind = 'time' | 'money' | 'external'

export interface NodeCostItem {
  kind: NodeCostKind
  label: string
  detail: string
}

export interface NodeCostSummary {
  costsTime: boolean
  costsMoney: boolean
  hasExternalEffect: boolean
  items: NodeCostItem[]
}

/** describeNodeCost reports upfront what a FlowgraphNode costs in time, money, or external effects. */
export function describeNodeCost(
  node: FlowgraphNode | undefined,
): NodeCostSummary {
  const summary: NodeCostSummary = {
    costsTime: false,
    costsMoney: false,
    hasExternalEffect: false,
    items: [],
  }
  if (!node) return summary

  const step: FlowgraphStep | undefined =
    node.step_presence?.case === 'step' ? node.step_presence.value : undefined
  if (step) {
    const execId = step.target?.exec?.controller?.id ?? ''
    const hasModel = execId === LLM_TRANSFORM_CONFIG_ID
    const hasSpend =
      (step.bound?.maxSpend ?? 0n) > 0n ||
      (step.target?.outputs ?? []).some((o) => o.name === SPEND_OUTPUT_NAME)
    const explicitKinds = new Set(step.effect?.kinds ?? [])
    if (hasModel) explicitKinds.add(FlowgraphEffectKind.MODEL)
    if (hasSpend) explicitKinds.add(FlowgraphEffectKind.SPEND)
    if (step.effect && explicitKinds.size === 0) {
      explicitKinds.add(FlowgraphEffectKind.EXTERNAL)
    }

    if (explicitKinds.has(FlowgraphEffectKind.MODEL)) {
      summary.costsMoney = true
      summary.costsTime = true
      summary.items.push({
        kind: 'money',
        label: 'Model call',
        detail:
          step.effect?.summary ||
          'Calls an AI model, which costs time and metered quota',
      })
    }
    if (explicitKinds.has(FlowgraphEffectKind.SPEND)) {
      summary.costsMoney = true
      const cap = step.bound?.maxSpend ?? 0n
      summary.items.push({
        kind: 'money',
        label: 'Metered spend',
        detail:
          step.effect?.summary ||
          (cap > 0n
            ? `Metered spend capped at ${cap.toString()}`
            : 'Incurs metered spend'),
      })
    }
    if (explicitKinds.has(FlowgraphEffectKind.EXTERNAL)) {
      summary.hasExternalEffect = true
      summary.costsTime = true
      summary.items.push({
        kind: 'external',
        label: 'External action',
        detail:
          step.effect?.summary ||
          'Acts outside the Space and cannot be undone by rollback',
      })
    }
    if (step.compositeFlowgraphKey) {
      summary.costsTime = true
      summary.items.push({
        kind: 'time',
        label: 'Nested subgraph',
        detail: `Runs child Flowgraph ${step.compositeFlowgraphKey}`,
      })
    }
    if (execId && !summary.costsTime) {
      summary.costsTime = true
      summary.items.push({
        kind: 'time',
        label: 'Worker task',
        detail: `Executes on a Forge Worker (${execId})`,
      })
    }
  }

  const req: FlowgraphRequirements | undefined =
    node.requirements_presence?.case === 'requirements'
      ? node.requirements_presence.value
      : undefined
  if (req) {
    if ((req.cards?.count ?? 0) > 0) {
      summary.costsTime = true
      summary.costsMoney = true
      summary.items.push({
        kind: 'money',
        label: 'GPU reservation',
        detail: `Reserves ${req.cards?.count ?? 0} GPU card(s)`,
      })
    }
    if ((req.milliCpu ?? 0n) > 0n || (req.memoryBytes ?? 0n) > 0n) {
      summary.costsTime = true
      summary.items.push({
        kind: 'time',
        label: 'Compute reservation',
        detail: `Reserves ${(req.milliCpu ?? 0n).toString()} milli-CPU and ${(req.memoryBytes ?? 0n).toString()} bytes memory`,
      })
    }
    if ((req.replicas ?? 0) > 1) {
      summary.costsTime = true
      summary.items.push({
        kind: 'time',
        label: 'Multiple replicas',
        detail: `Runs ${req.replicas} copies across distinct Devices`,
      })
    }
  }
  return summary
}
