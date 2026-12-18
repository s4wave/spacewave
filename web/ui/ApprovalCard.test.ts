import { describe, expect, it } from 'vitest'

import {
  answerOf,
  draftOf,
  emptyApproval,
  reduceApproval,
  type ApprovalAsk,
} from './approval-card.js'

// ask builds an ask in the given phase.
function ask(phase: ApprovalAsk['phase']): ApprovalAsk {
  return { key: 'a', kind: 'check', options: ['x', 'y'], phase }
}

describe('reduceApproval', () => {
  it('replaces a radio pick and clears it when words answer instead', () => {
    // Pick twice on a radio ask, then answer it in words.
    let s = reduceApproval(emptyApproval, {
      type: 'pick',
      key: 'a',
      kind: 'radio',
      option: 'x',
    })
    s = reduceApproval(s, {
      type: 'pick',
      key: 'a',
      kind: 'radio',
      option: 'y',
    })
    expect(s.drafts.a).toEqual({ picked: ['y'], text: '' })
    s = reduceApproval(s, { type: 'text', key: 'a', kind: 'radio', text: 'z' })
    expect(s.drafts.a).toEqual({ picked: [], text: 'z' })
  })

  it('toggles check picks and keeps the words beside them', () => {
    let s = reduceApproval(emptyApproval, {
      type: 'text',
      key: 'a',
      kind: 'check',
      text: 'note',
    })
    for (const option of ['x', 'y', 'x']) {
      s = reduceApproval(s, { type: 'pick', key: 'a', kind: 'check', option })
    }
    expect(s.drafts.a).toEqual({ picked: ['y'], text: 'note' })
  })

  it('keeps each ask its own draft as the counter moves', () => {
    let s = reduceApproval(emptyApproval, {
      type: 'text',
      key: 'a',
      kind: 'check',
      text: 'first',
    })
    s = reduceApproval(s, { type: 'go', at: 1 })
    expect(s.at).toBe(1)
    expect(s.drafts.a?.text).toBe('first')
  })

  it('drops the draft once the ask takes no answer', () => {
    const s = reduceApproval(emptyApproval, {
      type: 'pick',
      key: 'a',
      kind: 'check',
      option: 'x',
    })
    for (const phase of ['open', 'sending', 'failed'] as const) {
      expect(draftOf(s, ask(phase)).picked, phase).toEqual(['x'])
    }
    for (const phase of ['confirmed', 'closed', 'expired'] as const) {
      expect(draftOf(s, ask(phase)).picked, phase).toEqual([])
    }
  })

  it('answers only a draft that holds something', () => {
    expect(answerOf({ picked: [], text: '  ' })).toBeUndefined()
    expect(answerOf({ picked: ['x'], text: ' why ' })).toEqual({
      options: ['x'],
      text: 'why',
    })
  })
})
