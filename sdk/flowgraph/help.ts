import { FlowgraphPortDirection, type FlowgraphNode } from './flowgraph.pb.js'
import {
  SCRIPT_COMMAND_PARAM,
  SCRIPT_EXEC_CONTROLLER_ID,
  SCRIPT_HELP_PARAM,
  SCRIPT_OUTPUT_FORMAT_PARAM,
  SCRIPT_REPO_PARAM,
  SCRIPT_REVISION_PARAM,
  SCRIPT_SAMPLE_ARGS_PARAM,
} from './script.js'

export interface PortHelp {
  name: string
  direction: 'input' | 'output'
  typeId: string
}

export interface ParamHelp {
  key: string
  value?: string
  description: string
}

export interface OperationHelp {
  operationId: string
  title: string
  summary: string
  inputs: PortHelp[]
  outputs: PortHelp[]
  parameters: ParamHelp[]
  example?: string
  troubleshooting: string[]
  docPath?: string
}

/** resolveOperationHelp builds contextual operation Help callable directly from a failed attempt. */
export function resolveOperationHelp(
  node: FlowgraphNode | undefined,
): OperationHelp {
  const inputs: PortHelp[] = []
  const outputs: PortHelp[] = []
  for (const port of node?.ports ?? []) {
    const direction =
      port.direction === FlowgraphPortDirection.INPUT ? 'input' : 'output'
    const entry: PortHelp = {
      name: port.name ?? '',
      direction,
      typeId: port.typeId ?? '',
    }
    if (direction === 'input') inputs.push(entry)
    else outputs.push(entry)
  }

  const params = node?.parameters ?? {}
  const step =
    node?.step_presence?.case === 'step' ? node.step_presence.value : undefined
  const execId = step?.target?.exec?.controller?.id ?? ''
  const typeId = node?.typeId ?? ''

  let operationId = typeId || 'flowgraph/operation'
  let title = typeId || 'Flowgraph operation'
  let summary =
    'Executes a Flowgraph node using its configured ports, bindings, and placement.'
  let example: string | undefined
  let docPath: string | undefined
  let troubleshooting: string[] = [
    "Check the node's placement status and bound object availability.",
    'Review the activation Task logs for runtime errors.',
  ]

  if (execId === SCRIPT_EXEC_CONTROLLER_ID || params[SCRIPT_COMMAND_PARAM]) {
    operationId = SCRIPT_EXEC_CONTROLLER_ID
    title = 'Script command'
    summary =
      params[SCRIPT_HELP_PARAM] ||
      'Runs a bound script command and separates human-readable text logs from structured output.'
    example = params[SCRIPT_SAMPLE_ARGS_PARAM] || params[SCRIPT_COMMAND_PARAM]
    docPath = 'developers/cli/01-cli-reference.md'
    troubleshooting = [
      "Inspect the attempt's text logs beside its structured output to find syntax or exit-code failures.",
      `Verify that the script emits valid ${params[SCRIPT_OUTPUT_FORMAT_PARAM] || 'json'} on its result output port.`,
      'Check that any referenced repository revision is available on the selected Forge Worker.',
    ]
  } else if (execId === 'space-exec/unixfs-extract-file') {
    operationId = execId
    title = 'Read changed file'
    summary = 'Reads the file named by an arrival key from a bound Drive.'
    troubleshooting = [
      'Verify that the upstream Event source is bound to an existing Drive object.',
      'Check that the changed file path exists in the arriving Drive revision.',
    ]
  } else if (execId === 'space-exec/unixfs-pack') {
    operationId = execId
    title = 'Pack a Drive'
    summary = 'Packs its input payload as a file in a new Drive snapshot.'
    troubleshooting = [
      'Ensure the upstream Step emitted data on the wired input port before packing.',
    ]
  } else if (execId === 'space-exec/llm-transform') {
    operationId = execId
    title = 'Model transform'
    summary =
      'Invokes a language or media model on the activation inputs and records metered spend.'
    troubleshooting = [
      'Verify that the model provider credentials and spend bound allow the activation.',
      'Review the prompt and output conditions when no output port is chosen.',
    ]
  } else if (step?.compositeFlowgraphKey) {
    operationId = 'flowgraph/composite'
    title = 'Composite subgraph'
    summary =
      'Runs the referenced child Flowgraph as one nested Step and returns its terminal output.'
    troubleshooting = [
      'Follow the causal failure path into the child Flowgraph run to inspect the failing leaf Step.',
      "Ensure the child Flowgraph exposes unconnected input ports matching this Step's inputs.",
    ]
  } else if (typeId === 'camera') {
    title = 'Camera stream'
    summary =
      'Publishes a live view-only frame track from a Device camera capability.'
    troubleshooting = [
      'Confirm the Device is online and its Device policy allows the camera node type.',
    ]
  } else if (typeId === 'flowgraph/event-source') {
    title = 'Event source'
    summary =
      'Watches a bound Space object and emits an activation whenever it changes.'
    troubleshooting = [
      'Bind Object to an existing Space object before starting a standing run.',
    ]
  } else if (typeId === 'flowgraph/object-sink') {
    title = 'Object sink'
    summary = 'Writes the newest Step output into the configured Space object.'
    troubleshooting = [
      'Verify that the sink object key is writable and its target type parameter matches the payload.',
    ]
  }

  const parameters: ParamHelp[] = Object.keys(params)
    .toSorted()
    .map((key) => ({
      key,
      value: params[key],
      description: describeParamKey(key),
    }))

  return {
    operationId,
    title,
    summary,
    inputs,
    outputs,
    parameters,
    example,
    troubleshooting,
    docPath,
  }
}

function describeParamKey(key: string): string {
  switch (key) {
    case SCRIPT_COMMAND_PARAM:
      return 'Command line executed on each activation'
    case SCRIPT_REPO_PARAM:
      return 'Repository object key providing the script'
    case SCRIPT_REVISION_PARAM:
      return 'Pinned revision executed by the script'
    case SCRIPT_OUTPUT_FORMAT_PARAM:
      return 'Structured output format parsed from the result port'
    case SCRIPT_HELP_PARAM:
      return 'Operator-supplied usage and failure guidance'
    case SCRIPT_SAMPLE_ARGS_PARAM:
      return 'Sample arguments for testing the operation'
    case 'type':
      return 'World object type written by the Object sink'
    default:
      return 'Node parameter'
  }
}
