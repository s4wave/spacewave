import * as fc from 'fast-check'
import type { Arbitrary, AsyncCommand, Command, Parameters } from 'fast-check'

/**
 * ModelPropertyOptions configures one fast-check stateful command-model run.
 * Environment overrides (PROP_SEED, PROP_SEQUENCES, PROP_STEPS) match the
 * historical Spacewave property-test controls so any failing seed replays
 * identically on demand.
 */
export interface ModelPropertyOptions {
  /** Number of random command sequences to execute (default 200). */
  numRuns?: number
  /** Maximum commands per sequence (default 40). */
  maxCommands?: number
  /** Fixed PRNG seed for deterministic replay (defaults to PROP_SEED or 0x5eed). */
  seed?: number
}

/**
 * ResolvedModelConfig holds the concrete fast-check parameters resolved from
 * caller defaults and optional environment overrides.
 */
interface ResolvedModelConfig {
  numRuns: number
  maxCommands: number
  seed: number
}

function resolveModelConfig(
  options: ModelPropertyOptions = {},
): ResolvedModelConfig {
  const envRuns = process.env.PROP_SEQUENCES
  const envSteps = process.env.PROP_STEPS
  const envSeed = process.env.PROP_SEED
  return {
    numRuns: envRuns ? Number(envRuns) : (options.numRuns ?? 200),
    maxCommands: envSteps ? Number(envSteps) : (options.maxCommands ?? 40),
    seed: envSeed ? Number(envSeed) : (options.seed ?? 0x5eed),
  }
}

/**
 * OutcomeTracker records how many times each named transition or branch
 * executed across a property run so tests can verify rare paths ran.
 */
export class OutcomeTracker {
  private readonly counts = new Map<string, number>()

  record(name: string): void {
    this.counts.set(name, (this.counts.get(name) ?? 0) + 1)
  }

  count(name: string): number {
    return this.counts.get(name) ?? 0
  }

  snapshot(): Record<string, number> {
    return Object.fromEntries([...this.counts].sort())
  }
}

/**
 * canonicalize strips undefined object fields and sorts keys recursively so
 * two snapshots compare by content rather than property insertion order.
 */
function canonicalize(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(canonicalize)
  if (value && typeof value === 'object') {
    return Object.fromEntries(
      Object.entries(value)
        .filter(([, v]) => v !== undefined)
        .sort(([a], [b]) => a.localeCompare(b))
        .map(([k, v]) => [k, canonicalize(v)]),
    )
  }
  return value
}

/** sameCanonical reports structural equality ignoring undefined fields and key order. */
export function sameCanonical(a: unknown, b: unknown): boolean {
  return JSON.stringify(canonicalize(a)) === JSON.stringify(canonicalize(b))
}

/**
 * runSyncModelProperty executes fast-check synchronous model-based command
 * sequences with automatic shrinking and deterministic seed replay. The caller
 * awaits it: fast-check reports a failed run by rejecting.
 */
export async function runSyncModelProperty<Model extends object, Real>(params: {
  commands: Arbitrary<Command<Model, Real>>[]
  setup: () => { model: Model; real: Real }
  options?: ModelPropertyOptions
}): Promise<void> {
  const cfg = resolveModelConfig(params.options)
  const fcParams: Parameters<[Iterable<Command<Model, Real>>]> = {
    numRuns: cfg.numRuns,
    seed: cfg.seed,
  }
  await fc.assert(
    fc.property(
      fc.commands(params.commands, {
        maxCommands: cfg.maxCommands,
        replayPath: process.env.PROP_REPLAY_PATH,
      }),
      (cmds) => {
        fc.modelRun(params.setup, cmds)
      },
    ),
    fcParams,
  )
}

/**
 * runAsyncModelProperty executes fast-check asynchronous model-based command
 * sequences with automatic shrinking and deterministic seed replay.
 */
export async function runAsyncModelProperty<
  Model extends object,
  Real,
>(params: {
  commands: Arbitrary<AsyncCommand<Model, Real>>[]
  setup: () => { model: Model; real: Real }
  options?: ModelPropertyOptions
}): Promise<void> {
  const cfg = resolveModelConfig(params.options)
  const fcParams: Parameters<[Iterable<AsyncCommand<Model, Real>>]> = {
    numRuns: cfg.numRuns,
    seed: cfg.seed,
  }
  await fc.assert(
    fc.asyncProperty(
      fc.commands(params.commands, {
        maxCommands: cfg.maxCommands,
        replayPath: process.env.PROP_REPLAY_PATH,
      }),
      async (cmds) => {
        await fc.asyncModelRun(params.setup, cmds)
      },
    ),
    fcParams,
  )
}
