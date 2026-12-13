#!/usr/bin/env bun
// check-knip-ratchet runs knip and compares unused files, exports, and types
// against .knip-baseline.json. Any new finding fails; removed findings print
// burn-down progress. Pass --update to refresh the baseline.

import { spawnSync } from 'node:child_process'
import { existsSync, readFileSync, writeFileSync } from 'node:fs'
import { resolve } from 'node:path'

interface KnipIssue {
  file: string
  files?: Array<{ name: string }>
  exports?: Array<{ name: string }>
  types?: Array<{ name: string }>
  enumMembers?: Record<string, Array<{ name: string }>>
}

interface KnipReport {
  files?: string[]
  issues?: KnipIssue[]
}

const root = resolve(import.meta.dir, '..')
const baselinePath = resolve(root, '.knip-baseline.json')
const update = process.argv.includes('--update')

const proc = spawnSync(
  resolve(root, 'node_modules/.bin/knip'),
  ['--reporter', 'json', '--no-progress', '--no-config-hints'],
  { cwd: root, encoding: 'utf8', maxBuffer: 64 * 1024 * 1024 },
)

if (proc.error) {
  console.error(`check-knip-ratchet: failed to run knip: ${proc.error.message}`)
  process.exit(1)
}

const raw = (proc.stdout ?? '').trim()
if (!raw.startsWith('{')) {
  console.error('check-knip-ratchet: knip did not emit JSON output')
  if (proc.stderr) console.error(proc.stderr)
  process.exit(1)
}

const report = JSON.parse(raw) as KnipReport
const found = new Set<string>()

for (const file of report.files ?? []) {
  found.add(`file:${file}`)
}
for (const issue of report.issues ?? []) {
  for (const unusedFile of issue.files ?? []) {
    found.add(`file:${unusedFile.name || issue.file}`)
  }
  for (const exp of issue.exports ?? []) {
    found.add(`export:${issue.file}:${exp.name}`)
  }
  for (const typ of issue.types ?? []) {
    found.add(`type:${issue.file}:${typ.name}`)
  }
}

const sorted = [...found].sort()

if (update) {
  writeFileSync(baselinePath, JSON.stringify(sorted, null, 2) + '\n')
  console.log(
    `check-knip-ratchet: wrote ${sorted.length} baseline entries to .knip-baseline.json`,
  )
  process.exit(0)
}

if (!existsSync(baselinePath)) {
  console.error(
    'check-knip-ratchet: .knip-baseline.json missing; run bun scripts/check-knip-ratchet.ts --update',
  )
  process.exit(1)
}

const baseline = new Set<string>(
  JSON.parse(readFileSync(baselinePath, 'utf8')) as string[],
)

const added = sorted.filter((entry) => !baseline.has(entry))
const removed = [...baseline].filter((entry) => !found.has(entry))

if (added.length > 0) {
  console.error(
    `check-knip-ratchet: ${added.length} new unused file/export/type finding(s) beyond .knip-baseline.json:`,
  )
  for (const entry of added.slice(0, 50)) {
    console.error(`  + ${entry}`)
  }
  if (added.length > 50) {
    console.error(`  ... and ${added.length - 50} more`)
  }
  console.error(
    'Remove the dead code, or add a real dynamic entrypoint to knip.config.ts.',
  )
  process.exit(1)
}

console.log(
  `check-knip-ratchet: PASS (${sorted.length} active, ${baseline.size} baseline, ${removed.length} burned down)`,
)
