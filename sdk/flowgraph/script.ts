import {
  FlowgraphPortDirection,
  type FlowgraphNode,
  type FlowgraphRun,
} from './flowgraph.pb.js'

export const SCRIPT_COMMAND_PARAM = 'script.command'
export const SCRIPT_REPO_PARAM = 'script.repo'
export const SCRIPT_REVISION_PARAM = 'script.revision'
export const SCRIPT_OUTPUT_FORMAT_PARAM = 'script.output_format'
export const SCRIPT_HELP_PARAM = 'script.help'
export const SCRIPT_SAMPLE_ARGS_PARAM = 'script.sample_args'
export const SCRIPT_EXEC_CONTROLLER_ID = 'space-exec/script-run'
export const SCRIPT_RESULT_PORT_NAME = 'result'
export const SCRIPT_LOGS_PORT_NAME = 'logs'

export interface ScriptBindingSpec {
  command: string
  repoObjectKey?: string
  revision?: string
  outputFormat?: string
  help?: string
  sampleArgs?: string
}

export interface AttemptArtifact {
  textLog?: string
  structuredText?: string
  failureReason?: string
}

export interface AttemptOutputComparison {
  attempt: number
  flowgraphRevision: bigint
  preparedRevisionId?: string
  label: string
  taskKey?: string
  outputPort?: string
  succeeded: boolean
  textLog?: string
  structuredOutput?: unknown
  structuredRaw?: string
  parseError?: string
  failureReason?: string
  helpAvailable: boolean
}

/** buildScriptStepNode constructs a FlowgraphNode bound to a script command with result and logs ports. */
export function buildScriptStepNode(spec: ScriptBindingSpec): FlowgraphNode {
  const format = spec.outputFormat || 'json'
  const parameters: Record<string, string> = {
    [SCRIPT_COMMAND_PARAM]: spec.command,
    [SCRIPT_OUTPUT_FORMAT_PARAM]: format,
  }
  if (spec.repoObjectKey) parameters[SCRIPT_REPO_PARAM] = spec.repoObjectKey
  if (spec.revision) parameters[SCRIPT_REVISION_PARAM] = spec.revision
  if (spec.help) parameters[SCRIPT_HELP_PARAM] = spec.help
  if (spec.sampleArgs) parameters[SCRIPT_SAMPLE_ARGS_PARAM] = spec.sampleArgs

  const cfgBytes = new TextEncoder().encode(
    JSON.stringify({
      command: spec.command,
      output_format: format,
      revision: spec.revision ?? '',
    }),
  )
  return {
    typeId: 'step',
    objectKey: spec.repoObjectKey ?? '',
    parameters,
    ports: [
      {
        name: 'in',
        direction: FlowgraphPortDirection.INPUT,
        typeId: 'activation',
      },
      {
        name: SCRIPT_RESULT_PORT_NAME,
        direction: FlowgraphPortDirection.OUTPUT,
        typeId: 'activation',
      },
      {
        name: SCRIPT_LOGS_PORT_NAME,
        direction: FlowgraphPortDirection.OUTPUT,
        typeId: 'text/log',
      },
    ],
    step_presence: {
      case: 'step',
      value: {
        target: {
          inputs: [{ name: 'in', inputType: 2, alias: 'in' }],
          outputs: [
            {
              name: SCRIPT_RESULT_PORT_NAME,
              outputType: 1,
              execOutput: SCRIPT_RESULT_PORT_NAME,
            },
            {
              name: SCRIPT_LOGS_PORT_NAME,
              outputType: 1,
              execOutput: SCRIPT_LOGS_PORT_NAME,
            },
          ],
          exec: {
            controller: {
              id: SCRIPT_EXEC_CONTROLLER_ID,
              rev: 1n,
              config: cfgBytes,
            },
          },
        },
      },
    },
  }
}

/**
 * compareScriptAttempts projects every activation of nodeId in run into a
 * labeled AttemptOutputComparison, keeping earlier succeeded outputs intact
 * and labeled by attempt and revision even when a later attempt fails.
 */
export function compareScriptAttempts(
  run: FlowgraphRun,
  nodeId: string,
  artifacts:
    | ReadonlyMap<string, AttemptArtifact>
    | Record<string, AttemptArtifact> = {},
): AttemptOutputComparison[] {
  const pausedReason =
    (run.pausedNode === nodeId ? run.pauseReason : undefined) ||
    run.pausedBranches?.find((b) => b.nodeId === nodeId)?.reason ||
    ''

  const lookupArtifact = (taskKey: string): AttemptArtifact | undefined =>
    artifacts instanceof Map
      ? (artifacts as ReadonlyMap<string, AttemptArtifact>).get(taskKey)
      : (artifacts as Record<string, AttemptArtifact>)[taskKey]

  const out: AttemptOutputComparison[] = []
  let seq = 0
  for (const act of run.activations ?? []) {
    if (act.nodeId !== nodeId) continue
    seq++
    const attempt = act.attempt || seq
    const rev =
      act.flowgraphRevision && act.flowgraphRevision > 0n
        ? act.flowgraphRevision
        : (run.flowgraphRevision ?? 0n)
    const art = lookupArtifact(act.taskKey ?? '')
    let failureReason = art?.failureReason || ''
    const succeeded = Boolean(act.done && act.output && !failureReason)
    if (!succeeded && !failureReason && act.done && !act.output) {
      failureReason = pausedReason
    }

    const raw = (art?.structuredText ?? '').trim()
    let structuredOutput: unknown
    let parseError: string | undefined
    if (raw) {
      try {
        structuredOutput = JSON.parse(raw)
      } catch (err) {
        parseError = `invalid structured output: ${err instanceof Error ? err.message : String(err)}`
      }
    }

    const label =
      rev > 0n
        ? `Attempt #${attempt} (rev ${rev.toString()})`
        : `Attempt #${attempt}`
    out.push({
      attempt,
      flowgraphRevision: rev,
      preparedRevisionId: act.preparedRevisionId || undefined,
      label,
      taskKey: act.taskKey || undefined,
      outputPort: act.output || undefined,
      succeeded,
      textLog: art?.textLog || undefined,
      structuredOutput,
      structuredRaw: raw || undefined,
      parseError,
      failureReason: failureReason || undefined,
      helpAvailable: true,
    })
  }
  return out
}
