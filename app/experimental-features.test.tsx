import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import {
  EXPERIMENTAL_FEATURES_STORAGE_KEY,
  areExperimentalFeaturesEnabled,
  setExperimentalFeaturesEnabled,
  useExperimentalFeaturesEnabled,
} from './experimental-features.js'

afterEach(() => {
  localStorage.removeItem(EXPERIMENTAL_FEATURES_STORAGE_KEY)
})

describe('experimental creator visibility', () => {
  it('enables experimental creators by default in dev builds', () => {
    expect(areExperimentalFeaturesEnabled(true)).toBe(true)
  })

  it('hides experimental creators by default in release builds', () => {
    expect(areExperimentalFeaturesEnabled(false)).toBe(false)
  })

  it('lets release browsers opt in and out with the owned preference', () => {
    setExperimentalFeaturesEnabled(true)

    expect(localStorage.getItem(EXPERIMENTAL_FEATURES_STORAGE_KEY)).toBe('1')
    expect(areExperimentalFeaturesEnabled(false)).toBe(true)

    setExperimentalFeaturesEnabled(false)

    expect(localStorage.getItem(EXPERIMENTAL_FEATURES_STORAGE_KEY)).toBeNull()
    expect(areExperimentalFeaturesEnabled(false)).toBe(false)
  })

  it('updates hook consumers when the owned preference changes', () => {
    const { result } = renderHook(() => useExperimentalFeaturesEnabled(false))

    expect(result.current).toBe(false)

    act(() => setExperimentalFeaturesEnabled(true))

    expect(result.current).toBe(true)

    act(() => setExperimentalFeaturesEnabled(false))

    expect(result.current).toBe(false)
  })
})
