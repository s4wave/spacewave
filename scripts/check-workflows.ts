// check-workflows fails when a GitHub workflow or local action runs an external
// action by anything but a full commit or a container image by anything but its
// digest, or when a workflow job takes its token's permissions from the
// repository's default.
//
// Whoever controls a tag or a branch of an action or an image can change what it runs, and
// some of these jobs hold signing keys and publish releases. The repository's
// default token may write, and the setting lives outside this repository, so
// each job or its workflow must list the scopes it needs.
//
// It reads .github in well under a second with no installed packages. Run it
// from the repository root: bun scripts/check-workflows.ts

import { Glob, YAML } from 'bun'
import { readFileSync } from 'node:fs'

// pinnedActionPattern matches an action or reusable workflow of another
// repository at a full commit.
const pinnedActionPattern = /^[\w.-]+\/[\w.-]+(?:\/[\w./-]+)?@[0-9a-f]{40}$/

// pinnedImagePattern matches a container action at an image digest.
const pinnedImagePattern = /^docker:\/\/[^@\s]+@sha256:[0-9a-f]{64}$/

// pinnedContainerPattern matches the image of a job's container or service at a
// digest, where the docker:// prefix is optional.
const pinnedContainerPattern = /^(?:docker:\/\/)?[^@\s]+@sha256:[0-9a-f]{64}$/

// workflowDir holds the workflows. Every other source is a local action.
const workflowDir = '.github/workflows/'

// sources are the files GitHub reads workflows and local actions from.
const sources = [
  `${workflowDir}*.{yml,yaml}`,
  '.github/actions/**/action.{yml,yaml}',
]

type YamlMap = Record<string, unknown>

function isMap(value: unknown): value is YamlMap {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

// isPinned reports whether a uses value always runs the same code. An action
// in this repository runs at the workflow's own commit.
function isPinned(uses: unknown): boolean {
  if (typeof uses !== 'string') return false
  return (
    uses.startsWith('./') ||
    pinnedActionPattern.test(uses) ||
    pinnedImagePattern.test(uses)
  )
}

// checkImage returns the problem of an image that pattern does not match. An
// image that is not text, or that an expression chooses, has no digest to read.
function checkImage(where: string, image: unknown, pattern: RegExp): string[] {
  if (typeof image === 'string' && pattern.test(image)) return []
  return [`${where}: pin image ${String(image)} to a sha256 digest`]
}

// checkContainers returns the problems of the images a job runs its steps in
// and beside. A container or service is an image or a mapping that names one.
function checkContainers(where: string, job: YamlMap): string[] {
  const containers: unknown[] = []
  if ('container' in job) containers.push(job.container)
  if (isMap(job.services)) {
    containers.push(...Object.values(job.services))
  } else if ('services' in job) {
    containers.push(job.services)
  }
  return containers.flatMap((container) =>
    checkImage(
      where,
      isMap(container) ? container.image : container,
      pinnedContainerPattern,
    ),
  )
}

// checkSteps returns the problems of the steps of one job or composite action.
function checkSteps(where: string, steps: unknown): string[] {
  if (!Array.isArray(steps)) return []
  return steps.flatMap((step: unknown) =>
    isMap(step) && 'uses' in step && !isPinned(step.uses)
      ? [`${where}: pin ${String(step.uses)} to a full commit`]
      : [],
  )
}

// checkAction returns the problems of a local action, which takes its caller's
// token. A composite action has steps. A container action must name a pinned
// image: a Dockerfile can start from an image this check does not read.
function checkAction(path: string, doc: YamlMap): string[] {
  if (!isMap(doc.runs)) return [`${path}: no runs`]
  const problems = checkSteps(path, doc.runs.steps)
  if (String(doc.runs.using).toLowerCase() === 'docker') {
    problems.push(...checkImage(path, doc.runs.image, pinnedImagePattern))
  }
  return problems
}

// checkFile returns the problems in the text of a workflow or action file. The
// path decides which it is, as it does for GitHub, so a stray key cannot make a
// workflow pass as an action.
export function checkFile(path: string, text: string): string[] {
  const doc: unknown = YAML.parse(text)
  if (!isMap(doc)) return [`${path}: not a YAML mapping`]
  if (!path.startsWith(workflowDir)) return checkAction(path, doc)

  if (!isMap(doc.jobs)) return [`${path}: no jobs`]
  return Object.entries(doc.jobs).flatMap(([name, job]) => {
    const where = `${path}: job ${name}`
    if (!isMap(job)) return [`${where}: not a YAML mapping`]
    const problems = [
      ...checkSteps(where, job.steps),
      ...checkContainers(where, job),
    ]

    // A job may call a reusable workflow instead of running steps.
    if ('uses' in job && !isPinned(job.uses)) {
      problems.push(`${where}: pin ${String(job.uses)} to a full commit`)
    }

    // The job's own block replaces the workflow's. The read-all and write-all
    // shorthands are strings and grant every scope.
    if (!isMap('permissions' in job ? job.permissions : doc.permissions)) {
      problems.push(`${where}: list the token permissions it needs`)
    }
    return problems
  })
}

// checkRepository returns the problems in every workflow and action under root.
export function checkRepository(root: string): string[] {
  const paths = sources
    .flatMap((source) => [
      ...new Glob(source).scanSync({ cwd: root, dot: true }),
    ])
    .sort()
  if (paths.length === 0) return [`${root}: no workflows found`]
  return paths.flatMap((path) =>
    checkFile(path, readFileSync(`${root}/${path}`, 'utf8')),
  )
}

if (import.meta.main) {
  const problems = checkRepository('.')
  for (const problem of problems) console.error(problem)
  if (problems.length > 0) process.exit(1)
}
