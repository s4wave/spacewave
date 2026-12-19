import { describe, expect, it } from 'vitest'

import {
  LayerRole,
  type LayerPlan,
} from '@go/github.com/s4wave/spacewave/os/workspace/authoring.pb.js'

import {
  applyBlock,
  duplicateLayers,
  initialProject,
  layerImpact,
  projectReducer,
} from './project-model.js'

const job = { request: { workspaceKey: 'os/workspace/a' }, replace: false }

const plan = (names: string[], blocked = false): LayerPlan => ({
  effectiveLayers: names.map((name, i) => ({
    name,
    effectiveOrder: i,
    role: LayerRole.REQUESTED,
  })),
  blocked,
})

describe('projectReducer', () => {
  it('drops an import answer for an older import', () => {
    let m = projectReducer(initialProject, { type: 'importStarted', job })
    const first = m.seq
    m = projectReducer(m, { type: 'importStarted', job })
    const late = projectReducer(m, {
      type: 'imported',
      seq: first,
      available: [],
    })
    expect(late).toBe(m)
    m = projectReducer(m, { type: 'imported', seq: m.seq, available: [] })
    expect(m.importing.kind).toBe('ready')
  })

  it('drops a preview for an older proposal', () => {
    let m = projectReducer(initialProject, {
      type: 'proposed',
      board: 'pi/4',
      layers: [{ name: 'pi/4' }],
    })
    const first = m.seq
    m = projectReducer(m, {
      type: 'proposed',
      board: 'pi/4',
      layers: [{ name: 'pi/4' }, { name: 'core' }],
    })
    expect(
      projectReducer(m, { type: 'previewed', seq: first, plan: plan(['x']) }),
    ).toBe(m)
    m = projectReducer(m, {
      type: 'previewed',
      seq: m.seq,
      plan: plan(['pi/4', 'core']),
    })
    expect(m.proposal && applyBlock(m.proposal)).toBeUndefined()
  })

  it('refuses to apply duplicates, pending, refused and blocked plans', () => {
    const base = { seq: 1, board: 'pi/4', layers: [{ name: 'core' }] }
    expect(duplicateLayers([{ name: 'a' }, { name: 'a' }])).toEqual(['a'])
    expect(
      applyBlock({
        ...base,
        layers: [{ name: 'core' }, { name: 'core' }],
        preview: { kind: 'ready', plan: plan(['core']) },
      }),
    ).toMatch(/more than once/)
    expect(applyBlock({ ...base, preview: { kind: 'pending' } })).toMatch(
      /Checking/,
    )
    expect(
      applyBlock({
        ...base,
        preview: { kind: 'failed', problem: { kind: 'other', text: 'nope' } },
      }),
    ).toBe('nope')
    expect(
      applyBlock({ ...base, preview: { kind: 'ready', plan: plan([], true) } }),
    ).toMatch(/cannot be merged/)
  })

  it('states the removal impact of a proposal', () => {
    const impact = layerImpact(
      plan(['base', 'util', 'pi/4', 'core']),
      plan(['base', 'core', 'pi/4', 'docker']),
    )
    expect(impact.added).toEqual(['docker'])
    expect(impact.dropped).toEqual(['util'])
    expect(impact.moved).toEqual(['core', 'pi/4'])
  })
})
