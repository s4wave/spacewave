import { describe, expect, it } from 'vitest'

import { PAIR_ACCEPT_FAILED, pairFailure } from './pair-copy.js'

describe('pairFailure', () => {
  it('keeps the error words after the lead-in', () => {
    expect(pairFailure(PAIR_ACCEPT_FAILED, new Error('bad offer'))).toEqual({
      lead: PAIR_ACCEPT_FAILED,
      detail: 'bad offer',
    })
  })

  it('draws only the lead-in for an error without words', () => {
    expect(pairFailure(PAIR_ACCEPT_FAILED, new Error(''))).toEqual({
      lead: PAIR_ACCEPT_FAILED,
    })
    expect(pairFailure(PAIR_ACCEPT_FAILED, undefined)).toEqual({
      lead: PAIR_ACCEPT_FAILED,
    })
  })
})
