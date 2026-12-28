// @vitest-environment happy-dom
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { ComparePanel } from './ComparePanel.js'
import { comparePosesAt, formatPoseComparison } from './pose-compare.js'

afterEach(() => {
  cleanup()
})

describe('ComparePanel', () => {
  it('shows the same two positions, ages, sources, distance apart and missing calibration in the Scene UI and text readout', () => {
    // Build a pinned-time comparison with two trackers and one separate estimate.
    const comparison = comparePosesAt(
      'frame/rover',
      1500,
      [
        {
          source: 'tracker/camera',
          transform: { position: { x: 3.6, y: 0, z: 0 }, scale: 1 },
          observedAt: 1000,
          confidence: 0.9,
          calibrationRev: 'cal-1',
        },
        {
          source: 'tracker/odom',
          transform: { position: { x: 4.2, y: 0.8, z: 0 }, scale: 1 },
          observedAt: 1200,
          calibrationRev: '',
        },
      ],
      [
        {
          source: 'estimate/fused',
          transform: { position: { x: 3.8, y: 0.2, z: 0 }, scale: 1 },
          observedAt: 1200,
          confidence: 0.85,
          rule: 'confidence-weighted',
          flowgraphKey: 'flowgraph/lab',
          nodeId: 'fuse-1',
          inputs: [
            {
              frameKey: 'frame/rover',
              source: 'tracker/camera',
              calibrationRev: 'cal-1',
            },
            {
              frameKey: 'frame/rover',
              source: 'tracker/odom',
            },
          ],
        },
      ],
      1000,
    )

    // Render the Scene comparison panel.
    const onClose = vi.fn()
    render(<ComparePanel comparison={comparison} onClose={onClose} />)

    // Verify concise missing calibration alert is displayed.
    const alert = screen.getByTestId('missing-calibration-warning')
    expect(alert.textContent).toBe(
      'Calibration missing on tracker/odom; positions are uncalibrated.',
    )

    // Verify the estimate row carries confidence and status matching the text readout.
    const estRow = screen
      .getByTestId('pose-comparison-panel')
      .querySelector('[data-estimate="estimate/fused"]')
    expect(estRow?.textContent).toContain('confidence 0.85')
    expect(estRow?.textContent).toContain('observed')

    // Verify the Scene UI rows and the canonical text readout contain the exact
    // same positions, ages, sources and distance apart.
    const readout = screen.getByTestId('pose-comparison-readout')
    expect(readout.textContent).toBe(formatPoseComparison(comparison))

    const panel = screen.getByTestId('pose-comparison-panel')
    for (const expected of [
      'tracker/camera',
      'tracker/odom',
      'pos (3.600, 0.000, 0.000) m',
      'pos (4.200, 0.800, 0.000) m',
      'age 500 ms',
      'age 300 ms',
      '1.000 m',
      'estimate/fused',
      'confidence-weighted',
    ]) {
      expect(panel.textContent).toContain(expected)
      expect(readout.textContent).toContain(expected)
    }
  })
})
