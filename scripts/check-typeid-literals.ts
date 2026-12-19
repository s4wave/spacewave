// check-typeid-literals fails when a hand-written TypeScript source declares a
// type ID or operation ID as a string literal. protoc-gen-es-typeid writes
// every such ID into a *_typeid.pb.ts beside its .proto, so a literal copy is a
// second source of truth that drifts from the schema. Import the generated
// constant instead.
//
// It scans the tracked and untracked, not ignored, .ts and .tsx files of the
// worktree, skipping generated, declaration and test sources, in well under a
// second. Run it from the repository root: bun scripts/check-typeid-literals.ts

import { execFileSync } from 'node:child_process'
import { readFileSync } from 'node:fs'

// allowlist names the only hand-written IDs, by path and constant, with their
// value. Each one names an object whose root block is no message of its own,
// so no .proto can carry its typeid option without pairing the ID with the
// wrong decoder. Moving, renaming or removing one updates this list.
export const allowlist: ReadonlyMap<string, string> = new Map([
  // Wizard objects all store the shared WizardState block from
  // sdk/world/wizard/wizard.proto; each ID only selects the viewer.
  [
    'app/device/add-device-wizard.ts#AddDeviceWizardTypeID',
    'wizard/device/add',
  ],
  ['app/vm/v86-wizard-config.ts#V86_WIZARD_TYPE_ID', 'wizard/vm/v86'],
  [
    'app/os/os-workspace-wizard.ts#OSWorkspaceWizardTypeID',
    'wizard/os/workspace',
  ],
  ['app/wizard/wizard-types.ts#ForgeJobWizardTypeID', 'wizard/forge/job'],
  ['app/wizard/wizard-types.ts#ForgeTaskWizardTypeID', 'wizard/forge/task'],
  ['app/wizard/wizard-types.ts#GitRepoWizardTypeID', 'wizard/git/repo'],
  ['app/wizard/intro.ts#IntroWizardTypeID', 'wizard/intro'],
  [
    'plugin/notes/notes-wizard-types.ts#NotesBlogWizardTypeID',
    'wizard/notes/blog',
  ],
  [
    'plugin/notes/notes-wizard-types.ts#NotesDocsWizardTypeID',
    'wizard/notes/docs',
  ],
  [
    'plugin/notes/notes-wizard-types.ts#NotesNotebookWizardTypeID',
    'wizard/notes/notebook',
  ],
  // Prometheus targets and time series store a KeyValueStore root.
  ['sdk/prom/prom.ts#TargetTypeID', 'prom/target'],
  ['sdk/timeseries/timeseries.ts#TimeSeriesTypeID', 'timeseries'],
  // A SQL database stores the SQL store root, not a message of its own.
  ['sdk/sql/sql.ts#SqlDbTypeID', 'sql/db'],
  // A Flowgraph node type names the node's implementation, not a World
  // object, so no .proto typeid option carries it; it mirrors Go's
  // sdk/unixfs/linkedfolder NodeTypeID.
  [
    'app/unixfs/linked-folder-status.ts#LinkedFolderNodeTypeID',
    'unixfs/linked-folder',
  ],
])

// idDeclPattern matches a const whose name marks a type or operation ID and
// whose value is a string literal, including a value oxfmt wrapped onto the
// next line. Names start with a capital letter, as module constants do, so a
// test's local variable such as testTypeID does not match.
const idDeclPattern =
  /^[ \t]*(?:export[ \t]+)?const[ \t]+([A-Z]\w*(?:TypeID|TypeId|TYPE_ID|OpID|OpId|OP_ID|BLOCK_TYPE|BlockType))\s*(?::\s*string\s*)?=\s*(['"`])([^'"`\n]*)\2/gm

// Finding is one hand-written ID declaration.
export interface Finding {
  path: string
  line: number
  name: string
  value: string
}

// isScanned reports whether path is a hand-written TypeScript source.
export function isScanned(path: string): boolean {
  if (!/\.tsx?$/.test(path)) {
    return false
  }
  if (/\.(pb|d)\.ts$|\.test\.tsx?$/.test(path)) {
    return false
  }
  return !/(^|\/)(node_modules|vendor)\//.test(path)
}

// scanSource lists the ID declarations in the source text of path.
export function scanSource(path: string, text: string): Finding[] {
  if (text.startsWith('// Code generated')) {
    return []
  }
  const findings: Finding[] = []
  for (const match of text.matchAll(idDeclPattern)) {
    const line = text.slice(0, match.index).split('\n').length
    findings.push({ path, line, name: match[1], value: match[3] })
  }
  return findings
}

// check returns the problems in findings: each declaration the allowlist does
// not name with the same value, and each allowlist entry no source declares.
export function check(
  findings: Finding[],
  allowed: ReadonlyMap<string, string> = allowlist,
): string[] {
  const problems: string[] = []
  const seen = new Set<string>()
  for (const f of findings) {
    const key = `${f.path}#${f.name}`
    if (allowed.get(key) === f.value) {
      seen.add(key)
      continue
    }
    problems.push(
      `${f.path}:${f.line}: ${f.name} = '${f.value}' is a hand-written ID; import the generated *TypeID from its *_typeid.pb.ts`,
    )
  }
  for (const key of allowed.keys()) {
    if (!seen.has(key)) {
      problems.push(
        `scripts/check-typeid-literals.ts: allowlist entry ${key} matches no declaration; update or remove it`,
      )
    }
  }
  return problems
}

// listSources lists the worktree's scanned files, relative to its root.
export function listSources(): string[] {
  const out = execFileSync(
    'git',
    [
      'ls-files',
      '-z',
      '--cached',
      '--others',
      '--exclude-standard',
      '--deduplicate',
      '--',
      '*.ts',
      '*.tsx',
    ],
    { encoding: 'utf8', maxBuffer: 64 << 20 },
  )
  return out.split('\0').filter((p) => p !== '' && isScanned(p))
}

// scanWorktree lists the ID declarations in the worktree's sources. A file
// deleted from the worktree but still in the index is skipped.
export function scanWorktree(): Finding[] {
  const findings: Finding[] = []
  for (const path of listSources()) {
    let text: string
    try {
      text = readFileSync(path, 'utf8')
    } catch (err) {
      if ((err as NodeJS.ErrnoException).code === 'ENOENT') {
        continue
      }
      throw err
    }
    findings.push(...scanSource(path, text))
  }
  return findings
}

if (import.meta.main) {
  const problems = check(scanWorktree())
  for (const p of problems) {
    console.error(p)
  }
  if (problems.length > 0) {
    process.exit(1)
  }
}
