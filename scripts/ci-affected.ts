#!/usr/bin/env bun

// ci-affected selects the work of each member job and writes it as GitHub
// Actions job outputs. Empty matrix jobs are skipped before setup. A full run
// selects every step. A delta run compares the checkout
// with a base commit: it tests the changed Go packages and every package whose
// tests depend on one, lints the changed Go packages, and runs the JavaScript
// checks when a JavaScript or TypeScript input changed. A job with no selected
// step is omitted from the matrix. A delta run selects only the TLA+ jobs
// whose models changed, even when a job definition
// selected the full suite, and the workflow skips the spec matrix when it
// lists none. Every spec job checks its
// configs through check:tla:configs and judges no mutant: the mutants take
// hours, so they leave the runs that gate a landing, and the mutants mode
// lists the nightly jobs that judge them.
//
// Usage: bun scripts/ci-affected.ts full
//        bun scripts/ci-affected.ts delta <base-commit> [head-commit]
//        bun scripts/ci-affected.ts mutants
//
// Outside GitHub Actions the outputs print to stdout.

import { spawnSync } from 'node:child_process'
import { appendFileSync, existsSync, readFileSync } from 'node:fs'
import { basename, dirname, join } from 'node:path'

import { goscriptShards } from './goscript-test.js'

// fullRunPaths select the full suite when changed: they define the jobs, the
// toolchain, or the lint rules, so no package graph bounds their effect.
const fullRunPaths = [
  /^\.github\/workflows\//,
  /^scripts\/ci-affected\.ts$/,
  /^scripts\/goscript-test\.ts$/,
  /^package\.json$/,
  /^bun\.lock$/,
  /^patches\//,
  /^\.golangci\.yml$/,
  /^\.custom-gcl\.yml$/,
  /^lint\//,
]

// checkerPaths are the full-run paths the spec jobs read: the checker and its
// version, which bun.lock pins. Any other full-run path leaves a delta run's
// spec jobs to the specs that changed.
const checkerPaths = [/^package\.json$/, /^bun\.lock$/, /^patches\//]

// jsInputs are the files the TypeScript typecheck, oxlint, and JavaScript
// tests read.
const jsInputs =
  /\.(ts|tsx|js|jsx|mjs|cjs|css|html)$|(^|\/)tsconfig[^/]*\.json$|^\.oxlintrc/

// sliceCoverageInputs are read by the wasm E2E slice coverage test.
const sliceCoverageInputs = /^e2e\/(wasm|scenario)\//

// Member is one job of the member matrix. roots are the Go package roots its
// test and lint scripts cover. The scripts read GO_PACKAGES and
// GO_LINT_PACKAGES and default to the roots.
interface Member {
  name: string
  roots: string[]
  build_script: string
  lint_go_script: string
  lint_js_script: string
  test_go_script: string
  test_js_script: string
}

const members: Member[] = [
  {
    name: 'auth',
    roots: ['auth'],
    build_script: '',
    lint_go_script: 'lint:go:auth',
    lint_js_script: 'lint:js:auth',
    test_go_script: 'test:go:auth',
    test_js_script: 'test:js:auth',
  },
  {
    name: 'forge',
    roots: ['forge'],
    build_script: '',
    lint_go_script: 'lint:go:forge',
    lint_js_script: 'lint:js:forge',
    test_go_script: 'test:go:forge',
    test_js_script: 'test:js:forge',
  },
  {
    name: 'net',
    roots: ['net'],
    build_script: 'build:net',
    lint_go_script: 'lint:go:net',
    lint_js_script: 'lint:js:net',
    test_go_script: 'test:go:net',
    test_js_script: 'test:js:net',
  },
  {
    name: 'identity',
    roots: ['identity'],
    build_script: '',
    lint_go_script: 'lint:go:identity',
    lint_js_script: 'lint:js:identity',
    test_go_script: 'test:go:identity',
    test_js_script: 'test:js:identity',
  },
  // The OS tree's lint also checks its Python QEMU and storage scripts.
  {
    name: 'os',
    roots: ['os'],
    build_script: '',
    lint_go_script: 'lint:os',
    lint_js_script: '',
    test_go_script: 'test:go:os',
    test_js_script: '',
  },
  {
    name: 'e2e',
    roots: ['e2e'],
    build_script: '',
    lint_go_script: 'lint:go:e2e',
    lint_js_script: '',
    test_go_script: 'test:go:e2e:wasm:slice-coverage',
    test_js_script: '',
  },
  {
    name: 'bldr',
    roots: ['bldr'],
    build_script: '',
    lint_go_script: '',
    lint_js_script: '',
    test_go_script: 'test:go:bldr',
    test_js_script: '',
  },
  // Each GoScript shard runs its test:go:goscript:<shard> script.
  ...Object.keys(goscriptShards).map((shard) => ({
    name: `goscript-${shard}`,
    roots: [],
    build_script: '',
    lint_go_script: '',
    lint_js_script: '',
    test_go_script: `test:go:goscript:${shard}`,
    test_js_script: '',
  })),
]

const alphaRoots = ['cmd', 'core', 'plugin', 'sdk']
const dbRoots = ['db', 'bldr/util/runtimeenv']
const startupTraceRoots = ['bldr', 'db']

// MemberEntry is one member matrix entry. go_packages and lint_packages are
// space-separated package directories. Empty lists mean the script's default
// packages.
interface MemberEntry extends Omit<Member, 'roots'> {
  go_packages: string
  lint_packages: string
}

// AlphaEntry is one alpha stage matrix entry.
interface AlphaEntry {
  name: string
  script: string
  check_script: string
  go_packages: string
}

// DbEntry is one db stage matrix entry. Each flag selects one step. The
// package lists narrow the step and are empty for the script's default
// packages.
interface DbEntry {
  name: string
  startup_trace: boolean
  lint_go: boolean
  lint_packages: string
  test_go: boolean
  go_packages: string
  test_go_js: boolean
  go_js_packages: string
  js: boolean
}

// dbChecks and dbTests are the two db stages with no step selected.
const dbChecks: DbEntry = {
  name: 'checks',
  startup_trace: false,
  lint_go: false,
  lint_packages: '',
  test_go: false,
  go_packages: '',
  test_go_js: false,
  go_js_packages: '',
  js: false,
}
const dbTests: DbEntry = { ...dbChecks, name: 'tests' }

// SpecEntry is one TLA+ spec job matrix entry: the configs it checks, with
// workers checker threads, within timeout minutes. In ownSpecJobs a config
// may be a Git pathspec glob that selects a family of configs.
interface SpecEntry {
  name: string
  configs: string
  workers: number
  timeout: number
}

// ownSpecJobs are the models that take minutes, each checked in its own job so
// no job nears its timeout, alone or with a family of configs whose times sum
// within the timeout. Every other config, including a new one, checks in the
// models job, whose configs take about 7 minutes on one core. A model that
// needs longer than 25 minutes on one core checks on the runner's four cores
// when tla-ts spreads the model across those cores and the run fits 25 minutes,
// and otherwise is made smaller. The times are on one core of a build host,
// which runs as fast as a GitHub runner.
const ownSpecJobs: SpecEntry[] = [
  {
    // OptimisticCommit-legacy takes 344 s and OptimisticCommit 222 s.
    name: 'OptimisticCommit',
    configs: 'db/s4db/OptimisticCommit*.cfg',
    workers: 1,
    timeout: 25,
  },
  {
    // The other models over a minute: FallbackFillQueue takes 108 s,
    // CacheBound 93 s, CacheBound-unbounded 78 s, ReplayWriteGate-Skip 73 s
    // and CloudConfigPublication 67 s.
    name: 'models-minutes',
    configs:
      'core/provider/local/FallbackFillQueue.cfg db/world/viewcache/CacheBound.cfg db/world/viewcache/CacheBound-unbounded.cfg core/space/world/ReplayWriteGate-Skip.cfg core/provider/spacewave/spec/CloudConfigPublication.cfg',
    workers: 1,
    timeout: 25,
  },
  {
    // The sixteen Transfer configs take 1630 s together, past one job, so
    // they split by target and source. Each source and target pair's
    // shared-none config dominates its family. These four take 497 s, the
    // shared-none config 371 s.
    name: 'Transfer-cloud-cloud',
    configs: 'core/provider/transfer/Transfer-tgt-cloud-src-cloud-*.cfg',
    workers: 1,
    timeout: 25,
  },
  {
    // These four take 605 s, the shared-none config 395 s.
    name: 'Transfer-cloud-local',
    configs: 'core/provider/transfer/Transfer-tgt-cloud-src-local-*.cfg',
    workers: 1,
    timeout: 25,
  },
  {
    // These eight take 528 s, each shared-none config about 160 s.
    name: 'Transfer-local',
    configs: 'core/provider/transfer/Transfer-tgt-local-*.cfg',
    workers: 1,
    timeout: 25,
  },
  {
    // AuditWalk takes 264 s and its siblings 41 s.
    name: 'AuditWalk',
    configs: 'db/block/gc/AuditWalk*.cfg',
    workers: 1,
    timeout: 25,
  },
  {
    // Adopt takes 1250 s on one core and 414 s on four, a million states.
    name: 'Adopt',
    configs: 'db/block/gc/Adopt.cfg',
    workers: 4,
    timeout: 25,
  },
  {
    // Settle-upgrade-g takes 240 s, Settle 110 s and the other five 183 s.
    name: 'Settle',
    configs:
      'db/block/gc/Settle.cfg db/block/gc/Settle-upgrade*.cfg db/block/gc/Settle-rollback.cfg db/block/gc/Settle-off.cfg db/block/gc/Settle-one.cfg',
    workers: 1,
    timeout: 25,
  },
  {
    // Settle-reopen-g takes 204 s and the other three 237 s.
    name: 'Settle-reopen',
    configs: 'db/block/gc/Settle-reopen-*.cfg db/block/gc/Settle-lost.cfg',
    workers: 1,
    timeout: 25,
  },
  {
    name: 'ReplaySkip-Stale',
    configs: 'core/space/world/ReplaySkip-Stale.cfg',
    workers: 1,
    timeout: 25,
  },
]

// MutantEntry is one nightly TLA+ mutant job matrix entry: the mutant sources
// it judges through check:tla:mutants, on one checker thread within timeout
// minutes. A source is a spec, for all of its mutants, its Foo.mutants.json,
// or one testdata config mutant.
interface MutantEntry {
  name: string
  targets: string
  timeout: number
}

// mutantEntries returns the nightly mutant job: one of every spec whose
// configs the spec jobs check.
function mutantEntries(): MutantEntry[] {
  const tlaFiles = trackedSpecs()
  const specs = new Set<string>()
  for (const config of specConfigs()) {
    const spec = specOf(config, tlaFiles)
    if (spec !== undefined) {
      specs.add(spec)
    }
  }
  return [{ name: 'specs', targets: [...specs].sort().join(' '), timeout: 120 }]
}

// Selection is the work one run performs.
interface Selection {
  mode: 'full' | 'delta'
  members: MemberEntry[]
  alpha: AlphaEntry[]
  db: DbEntry[]
  specs: SpecEntry[]
}

// Graph is the module's package graph from go list.
interface Graph {
  // dirs maps each package directory, relative to the module root, to its
  // import path.
  dirs: Map<string, string>
  // dependents maps each import path, in or outside the module, to the module
  // packages whose tests depend on it.
  dependents: Map<string, Set<string>>
  // module is the main module path.
  module: string
}

// run executes a command and returns its standard output, exiting on failure.
function run(command: string, args: string[]): string {
  const result = spawnSync(command, args, {
    encoding: 'utf8',
    maxBuffer: 256 * 1024 * 1024,
    stdio: ['ignore', 'pipe', 'inherit'],
  })
  if (result.status !== 0) {
    console.error(`ci-affected: ${command} ${args.join(' ')} failed`)
    process.exit(1)
  }
  return result.stdout
}

// loadGraph reads every package and its test dependencies with the build tags
// the member tests use.
function loadGraph(): Graph {
  // Read the host build's transitive test dependency graph.
  const module = run('go', ['list', '-m']).trim()
  const template = '{{.ImportPath}}\t{{.ForTest}}\t{{.Dir}}\t{{join .Deps ","}}'
  const out = run('go', [
    'list',
    '-e',
    '-test',
    '-tags',
    'purego,skip_e2e',
    '-f',
    template,
    './...',
  ])

  // Index directories and reverse dependencies, including test variants.
  const root = process.cwd()
  const dirs = new Map<string, string>()
  const dependents = new Map<string, Set<string>>()
  for (const line of out.split('\n')) {
    if (line === '') {
      continue
    }

    // A test variant stands for the package it tests. A test main adds nothing.
    const [importPath, forTest, dir, deps] = line.split('\t')
    if (importPath.endsWith('.test')) {
      continue
    }
    const pkg = forTest || importPath
    if (!forTest) {
      dirs.set(relativeDir(root, dir), pkg)
    }

    // Record the package as a dependent of each package it builds against.
    for (const dep of deps.split(',')) {
      const name = dep.replace(/ \[.*\]$/, '')
      let set = dependents.get(name)
      if (!set) {
        set = new Set()
        dependents.set(name, set)
      }
      set.add(pkg)
    }
  }
  return { dirs, dependents, module }
}

// relativeDir returns dir relative to root, with '.' for the root itself.
function relativeDir(root: string, dir: string): string {
  if (dir === root) {
    return '.'
  }
  return dir.slice(root.length + 1)
}

// packageOf returns the import path of the package that owns a changed file. A
// Go file belongs to the package in its own directory. No package owns a Go
// file that build constraints exclude. Other files, such as embeds and testdata,
// belong to the nearest enclosing package below the repository root.
function packageOf(graph: Graph, file: string): string | undefined {
  if (file.endsWith('.go')) {
    return graph.dirs.get(dirname(file))
  }
  for (let dir = dirname(file); dir !== '.'; dir = dirname(dir)) {
    const pkg = graph.dirs.get(dir)
    if (pkg !== undefined) {
      return pkg
    }
  }
  return undefined
}

// changedModules returns the module paths whose required version differs
// between the base and head go.mod. It returns undefined when a directive
// other than require changed, since that can affect every package.
function changedModules(base: string, head: string): Set<string> | undefined {
  // Compare required versions separately from toolchain and module directives.
  const before = parseGoMod(run('git', ['show', `${base}:go.mod`]))
  const after = parseGoMod(run('git', ['show', `${head}:go.mod`]))
  if (before.other !== after.other) {
    return undefined
  }

  // Include added, updated and removed module requirements.
  const changed = new Set<string>()
  for (const [path, version] of after.require) {
    if (before.require.get(path) !== version) {
      changed.add(path)
    }
  }
  for (const path of before.require.keys()) {
    if (!after.require.has(path)) {
      changed.add(path)
    }
  }
  return changed
}

// parseGoMod splits go.mod into its required module versions and the text of
// every other directive.
function parseGoMod(text: string): {
  require: Map<string, string>
  other: string
} {
  // Normalize require entries and retain every other directive for comparison.
  const require = new Map<string, string>()
  const other: string[] = []
  let inRequire = false
  for (const raw of text.split('\n')) {
    const line = raw.replace(/\/\/.*$/, '').trim()
    if (line === '') {
      continue
    }

    // Track require blocks and single-line requires.
    if (line === 'require (') {
      inRequire = true
      continue
    }
    if (inRequire && line === ')') {
      inRequire = false
      continue
    }
    const fields = line.replace(/^require\s+/, '').split(/\s+/)
    if (inRequire || line.startsWith('require ')) {
      require.set(fields[0], fields[1])
      continue
    }
    other.push(line)
  }
  return { require, other: other.join('\n') }
}

// within reports whether a package directory lies under one of the roots.
function within(dir: string, roots: string[]): boolean {
  return roots.some((root) => dir === root || dir.startsWith(root + '/'))
}

// packageDirs returns the sorted ./ directories of the given import paths that
// lie under roots.
function packageDirs(
  graph: Graph,
  pkgs: Set<string>,
  roots: string[],
): string[] {
  const out: string[] = []
  for (const [dir, pkg] of graph.dirs) {
    if (pkgs.has(pkg) && within(dir, roots)) {
      out.push(dir === '.' ? '.' : './' + dir)
    }
  }
  return out.sort()
}

// goscriptPackages returns the import paths of the packages the GoScript
// shards test.
function goscriptPackages(graph: Graph): Set<string> {
  const out = new Set<string>()
  for (const pkg of Object.values(goscriptShards).flat()) {
    out.add(pkg.startsWith('./') ? graph.module + '/' + pkg.slice(2) : pkg)
  }
  return out
}

// gitFiles returns the tracked files the pathspecs select.
function gitFiles(pathspecs: string[]): string[] {
  return run('git', ['ls-files', '--', ...pathspecs])
    .split('\n')
    .filter((file) => file !== '')
}

// specConfigs returns every model config the spec jobs check: the tracked
// .cfg files outside testdata.
function specConfigs(): string[] {
  return run('git', ['ls-files', '*.cfg', ':!:**/testdata/**'])
    .split('\n')
    .filter((file) => file !== '')
}

// specEntries returns the spec jobs that check a config selected allows: each
// own job, holding those of its configs selected allows, and a models job of
// the other configs selected allows.
function specEntries(selected: (config: string) => boolean): SpecEntry[] {
  // Partition configs between dedicated jobs and the shared model job.
  const all = specConfigs()
  const runnable = new Set(all)
  const jobs = ownSpecJobs.map((job) => ({
    job,
    configs: gitFiles(job.configs.split(' ')).filter((cfg) =>
      runnable.has(cfg),
    ),
  }))
  const own = new Set(jobs.flatMap((j) => j.configs))
  const models = all.filter((cfg) => !own.has(cfg) && selected(cfg))

  // Emit only dedicated jobs with a selected config.
  const entries: SpecEntry[] = []
  for (const { job, configs } of jobs) {
    const chosen = configs.filter(selected)
    if (chosen.length > 0) {
      entries.push({ ...job, configs: chosen.join(' ') })
    }
  }

  // Keep the remaining configs together in the shared model job.
  if (models.length > 0) {
    entries.unshift({
      name: 'models',
      configs: models.join(' '),
      workers: 1,
      timeout: 25,
    })
  }
  return entries
}

// deltaSpecs returns the spec jobs a delta run checks: the models whose
// config, spec or spec modules changed.
function deltaSpecs(files: string[]): SpecEntry[] {
  return specEntries(changedSpec(files))
}

// specOf returns the spec the checker pairs config with: the .tla in its
// directory with the longest stem that is the config's name or a dash
// separated prefix of the config's name, or undefined when no stem matches.
// The checker skips configs with no matching spec.
function specOf(config: string, tlaFiles: Set<string>): string | undefined {
  // Find the longest matching spec stem in the config's directory.
  const dir = dirname(config)
  const name = basename(config, '.cfg')
  let best: string | undefined
  for (const file of tlaFiles) {
    if (dirname(file) !== dir) {
      continue
    }
    const stem = basename(file, '.tla')
    if (
      (name === stem || name.startsWith(stem + '-')) &&
      (!best || stem.length > basename(best, '.tla').length)
    ) {
      best = file
    }
  }
  return best
}

// specModules returns spec and every module of its directory it EXTENDS or
// INSTANCEs, directly or through another. The checker reads the remaining
// modules from its own package, which bun.lock pins.
function specModules(spec: string): Set<string> {
  // Walk local module references, retaining a visited set for cyclic imports.
  const dir = dirname(spec)
  const seen = new Set<string>()
  const queue = [spec]
  for (let file = queue.pop(); file !== undefined; file = queue.pop()) {
    if (seen.has(file) || !existsSync(file)) {
      continue
    }
    seen.add(file)
    const text = readFileSync(file, 'utf8')
    for (const [, list] of text.matchAll(/\bEXTENDS\s+(\w+(?:\s*,\s*\w+)*)/g)) {
      list
        .split(',')
        .forEach((name) => queue.push(join(dir, name.trim() + '.tla')))
    }
    for (const [, name] of text.matchAll(/\bINSTANCE\s+(\w+)/g)) {
      queue.push(join(dir, name + '.tla'))
    }
  }
  return seen
}

// trackedSpecs returns the tracked .tla files outside testdata.
function trackedSpecs(): Set<string> {
  return new Set(
    run('git', ['ls-files', '*.tla', ':!:**/testdata/**'])
      .split('\n')
      .filter((file) => file !== ''),
  )
}

// changedSpec reports whether a model config is affected by files: the
// config, its spec or a module the spec reads changed.
function changedSpec(files: string[]): (config: string) => boolean {
  const changed = new Set(files)
  const tlaFiles = trackedSpecs()
  return (config) => {
    if (changed.has(config)) {
      return true
    }
    const spec = specOf(config, tlaFiles)
    return (
      spec !== undefined &&
      [...specModules(spec)].some((file) => changed.has(file))
    )
  }
}

// fullSelection selects every job with each script's default packages.
function fullSelection(): Selection {
  return {
    mode: 'full',
    specs: specEntries(() => true),
    members: members.map(({ roots: _, ...member }) => ({
      ...member,
      go_packages: '',
      lint_packages: '',
    })),
    alpha: [
      {
        name: 'test-go',
        script: 'test:go:alpha',
        check_script: 'typecheck',
        go_packages: '',
      },
      {
        name: 'test-js',
        script: 'test:js:alpha',
        check_script: 'lint:js:alpha',
        go_packages: '',
      },
      {
        name: 'lint-go',
        script: 'lint:go:alpha',
        check_script: '',
        go_packages: '',
      },
    ],
    db: [
      { ...dbChecks, startup_trace: true, lint_go: true },
      { ...dbTests, test_go: true, test_go_js: true, js: true },
    ],
  }
}

// deltaSelection selects the work the changes since base need.
function deltaSelection(base: string, head = 'HEAD'): Selection {
  // Read the exact comparison range before mapping it to packages.
  const files = run('git', ['diff', '--name-only', base, head])
    .split('\n')
    .filter((file) => file !== '')
  console.error(`ci-affected: ${files.length} files changed since ${base}`)

  // Configuration and toolchain changes reach every job.
  const fullFile = files.find((file) =>
    fullRunPaths.some((re) => re.test(file)),
  )
  if (fullFile) {
    console.error(`ci-affected: ${fullFile} selects the full suite`)
    const full = fullSelection()
    if (files.some((file) => checkerPaths.some((re) => re.test(file)))) {
      return full
    }
    return { ...full, specs: deltaSpecs(files) }
  }

  // Map changed files to changed packages, and changed module versions to the
  // packages that import those modules.
  const graph = loadGraph()
  const changed = new Set<string>()
  for (const file of files) {
    const pkg = packageOf(graph, file)
    if (pkg !== undefined) {
      changed.add(pkg)
    }
  }
  const tested = new Set(changed)
  let modulesChanged = false
  if (files.includes('go.mod')) {
    const modules = changedModules(base, head)
    if (!modules) {
      console.error('ci-affected: a go.mod directive selects the full suite')
      return fullSelection()
    }
    modulesChanged = modules.size > 0
    for (const [dep, users] of graph.dependents) {
      if ([...modules].some((m) => dep === m || dep.startsWith(m + '/'))) {
        users.forEach((pkg) => tested.add(pkg))
      }
    }
  }

  // Add every package whose tests build against a changed package.
  for (const pkg of changed) {
    graph.dependents.get(pkg)?.forEach((dep) => tested.add(dep))
  }
  console.error(
    `ci-affected: ${changed.size} packages changed, ${tested.size} selected`,
  )

  // Build every member entry, clearing the steps with no work.
  const js = files.some((file) => jsInputs.test(file))
  const goscript = goscriptPackages(graph)
  const goscriptSelected =
    modulesChanged || [...goscript].some((pkg) => tested.has(pkg))
  const sliceCoverage = files.some((file) => sliceCoverageInputs.test(file))
  const osPython = files.some(
    (file) => file.startsWith('os/') && file.endsWith('.py'),
  )
  const memberEntries: MemberEntry[] = []
  for (const { roots, ...member } of members) {
    const goPackages = packageDirs(graph, tested, roots)
    const lintPackages = packageDirs(graph, changed, roots)
    let testGo = goPackages.length > 0 ? member.test_go_script : ''
    let lintGo = lintPackages.length > 0 ? member.lint_go_script : ''
    if (member.name === 'os' && osPython) {
      lintGo = member.lint_go_script
    }
    if (member.name === 'e2e') {
      testGo = sliceCoverage ? member.test_go_script : ''
    }
    if (member.name.startsWith('goscript-')) {
      testGo = goscriptSelected ? member.test_go_script : ''
    }
    memberEntries.push({
      ...member,
      build_script: js ? member.build_script : '',
      lint_go_script: lintGo,
      lint_js_script: js ? member.lint_js_script : '',
      test_go_script: testGo,
      test_js_script: js ? member.test_js_script : '',
      go_packages: member.name === 'e2e' ? '' : goPackages.join(' '),
      lint_packages: lintPackages.join(' '),
    })
  }

  // Build every alpha stage, clearing the steps with no work.
  const alphaTested = packageDirs(graph, tested, alphaRoots)
  const alphaChanged = packageDirs(graph, changed, alphaRoots)
  const alpha: AlphaEntry[] = [
    {
      name: 'test-go',
      script: alphaTested.length > 0 ? 'test:go:alpha' : '',
      check_script: js ? 'typecheck' : '',
      go_packages: alphaTested.join(' '),
    },
    {
      name: 'test-js',
      script: js ? 'test:js:alpha' : '',
      check_script: js ? 'lint:js:alpha' : '',
      go_packages: '',
    },
    {
      name: 'lint-go',
      script: alphaChanged.length > 0 ? 'lint:go:alpha' : '',
      check_script: '',
      go_packages: alphaChanged.join(' '),
    },
  ]

  // Build both db stages, clearing the steps with no work. The js-only Go tests cover every
  // product tree, so they take every selected package. The graph is the host
  // build's, so a delta run misses a js-only test whose dependency changed
  // only in js-tagged files; the daily full run covers it.
  const dbTested = packageDirs(graph, tested, dbRoots)
  const dbChanged = packageDirs(graph, changed, dbRoots)
  const startupTrace = packageDirs(graph, tested, startupTraceRoots).length > 0
  const goJS = packageDirs(graph, tested, [...graph.dirs.keys()])
  const db: DbEntry[] = [
    {
      ...dbChecks,
      startup_trace: startupTrace,
      lint_go: dbChanged.length > 0,
      lint_packages: dbChanged.join(' '),
    },
    {
      ...dbTests,
      test_go: dbTested.length > 0,
      go_packages: dbTested.join(' '),
      test_go_js: goJS.length > 0,
      go_js_packages: goJS.join(' '),
      js,
    },
  ]

  // Models follow changes to their specs, configs and local modules.
  const specs = deltaSpecs(files)
  console.error(`ci-affected: ${specs.length} spec jobs selected`)

  return {
    mode: 'delta',
    specs,
    members: memberEntries,
    alpha,
    db,
  }
}

// matrix returns a JSON matrix value of include.
const matrix = (include: object[]) => JSON.stringify({ include })

// writeSelection publishes the selection as job outputs.
function writeSelection(selection: Selection) {
  writeOutputs({
    mode: selection.mode,
    lean: String(
      selection.mode === 'full' ||
        changedFiles.some((file) => /^(lean\/|core\/sobject\/)/.test(file)),
    ),
    python: String(
      selection.mode === 'full' ||
        changedFiles.some((file) =>
          /^(python\/|spacewave_resource\/|bldr\/resource\/|core\/resource\/session\/|sdk\/(root|session)\/)/.test(
            file,
          ),
        ),
    ),
    members: matrix(
      selection.members.filter(
        (entry) =>
          entry.build_script ||
          entry.lint_go_script ||
          entry.lint_js_script ||
          entry.test_go_script ||
          entry.test_js_script,
      ),
    ),
    alpha: matrix(
      selection.alpha.filter((entry) => entry.script || entry.check_script),
    ),
    db: matrix(
      selection.db.filter(
        (entry) =>
          entry.startup_trace ||
          entry.lint_go ||
          entry.test_go ||
          entry.test_go_js ||
          entry.js,
      ),
    ),
    specs: matrix(selection.specs),
  })
}

// writeOutputs publishes outputs as job outputs.
function writeOutputs(outputs: Record<string, string>) {
  const text = Object.entries(outputs)
    .map(([key, value]) => `${key}=${value}\n`)
    .join('')

  const path = process.env.GITHUB_OUTPUT
  if (path) {
    appendFileSync(path, text)
  }
  process.stdout.write(text)
}

const [mode, base, head] = process.argv.slice(2)
const changedFiles =
  mode === 'delta' && base
    ? run('git', ['diff', '--name-only', base, head || 'HEAD'])
        .trim()
        .split('\n')
    : []
if (mode === 'full') {
  writeSelection(fullSelection())
} else if (mode === 'delta' && base) {
  writeSelection(deltaSelection(base, head))
} else if (mode === 'mutants') {
  writeOutputs({
    mutants: matrix(mutantEntries()),
  })
} else {
  console.error('usage: ci-affected.ts full | delta <base-commit> | mutants')
  process.exit(2)
}
