import { describe, expect, test } from 'bun:test'
import { resolve } from 'node:path'

import { checkFile, checkRepository } from './check-workflows.js'

const commit = '3d3c42e5aac5ba805825da76410c181273ba90b1'
const digest = `sha256:${'a'.repeat(64)}`
const workflowPath = '.github/workflows/w.yml'
const actionPath = '.github/actions/a/action.yml'

// workflow builds a workflow with one job that runs the action uses names.
function workflow(uses: string, permissions = 'permissions: {contents: read}') {
  return `
on: push
${permissions}
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo hi
      - uses: ${uses}
`
}

describe('check-workflows', () => {
  test('accepts this repository', () => {
    expect(checkRepository(resolve(import.meta.dir, '..'))).toEqual([])
  })

  test('accepts an action that always runs the same code', () => {
    for (const uses of [
      `actions/checkout@${commit} # v7.0.1`,
      `github/codeql-action/init@${commit}`,
      './.github/actions/prune-go-cache',
      `docker://alpine@sha256:${'a'.repeat(64)}`,
    ]) {
      expect(checkFile(workflowPath, workflow(uses))).toEqual([])
    }
  })

  test('refuses an action that another repository can change', () => {
    for (const uses of [
      'actions/checkout@v7',
      'actions/checkout@main',
      'actions/checkout@3d3c42e',
      'actions/checkout',
      'docker://alpine:3',
      `actions/checkout@v7 # ${commit}`,
    ]) {
      expect(checkFile(workflowPath, workflow(uses))).toHaveLength(1)
    }
  })

  test('checks reusable workflows and composite actions', () => {
    const call = (ref: string) =>
      `permissions: {}\njobs: {call: {uses: "o/r/.github/workflows/w.yml@${ref}"}}`
    expect(checkFile(workflowPath, call(commit))).toEqual([])
    expect(checkFile(workflowPath, call('v1'))).toHaveLength(1)

    const action = (ref: string) =>
      `runs: {using: composite, steps: [{uses: "o/r@${ref}"}]}`
    expect(checkFile(actionPath, action(commit))).toEqual([])
    expect(checkFile(actionPath, action('v1'))).toHaveLength(1)
  })

  test('tells a workflow from an action by its path', () => {
    // A runs key does not hide the jobs of a workflow.
    const hidden = `runs: {using: composite, steps: []}\n${workflow('o/r@v1', '')}`
    expect(checkFile(workflowPath, hidden)).toHaveLength(2)
    expect(checkFile('.github/workflows/action.yml', hidden)).toHaveLength(2)
    expect(checkFile(actionPath, workflow(`o/r@${commit}`))).toEqual([
      `${actionPath}: no runs`,
    ])
  })

  test('refuses a container action without a pinned image', () => {
    const action = (using: string, image: string) =>
      `runs: {using: ${using}, image: "${image}"}`
    expect(
      checkFile(actionPath, action('docker', `docker://alpine@${digest}`)),
    ).toEqual([])
    for (const image of [
      'docker://alpine:3',
      'docker://alpine',
      'Dockerfile',
    ]) {
      expect(checkFile(actionPath, action('docker', image))).toHaveLength(1)
      expect(checkFile(actionPath, action('Docker', image))).toHaveLength(1)
    }
    expect(checkFile(actionPath, 'runs: {using: docker}')).toHaveLength(1)
    expect(
      checkFile(actionPath, 'runs: {using: node24, main: index.js}'),
    ).toEqual([])
  })

  test('refuses a job container or service without a pinned image', () => {
    const job = (fields: string) =>
      `permissions: {}\njobs: {build: {steps: [], ${fields}}}`
    for (const fields of [
      `container: "node:24@${digest}"`,
      `container: {image: "ghcr.io/o/node@${digest}", options: --cpus 1}`,
      `services: {db: {image: "postgres:18@${digest}"}}`,
      'services: {}',
    ]) {
      expect(checkFile(workflowPath, job(fields))).toEqual([])
    }
    for (const fields of [
      'container: "node:24"',
      'container: {image: "node:24"}',
      'container: {options: --cpus 1}',
      'container: "node@sha256:abc"',
      `container: "node@${digest}0"`,
      'container: "${{ matrix.image }}"',
      'services: {db: {image: postgres}}',
      `services: {a: {image: "a@${digest}"}, b: {image: "b:1"}}`,
      'services: "${{ fromJSON(inputs.services) }}"',
    ]) {
      expect(checkFile(workflowPath, job(fields))).toHaveLength(1)
    }
  })

  test('refuses a job that does not list its token permissions', () => {
    const uses = `actions/checkout@${commit}`
    for (const permissions of [
      '',
      'permissions:',
      'permissions: write-all',
      'permissions: read-all',
    ]) {
      expect(checkFile(workflowPath, workflow(uses, permissions))).toEqual([
        `${workflowPath}: job build: list the token permissions it needs`,
      ])
    }

    // A job's own block counts, and replaces the workflow's.
    const job = (permissions: string) =>
      `permissions: {contents: read}\njobs: {build: {permissions: ${permissions}, steps: []}}`
    expect(checkFile(workflowPath, job('{contents: write}'))).toEqual([])
    expect(checkFile(workflowPath, job('write-all'))).toHaveLength(1)
  })
})
