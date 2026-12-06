import React, { useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { SkiffOSWorkspace } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'
import { OSEditorView, type OSEditorBuildState } from './OSEditorView.js'

describe('OSEditorView', () => {
  afterEach(() => {
    cleanup()
  })

  it('edits board, composable layers, packages, and opt-in build toggles', async () => {
    const user = userEvent.setup()
    const onBuild = vi.fn()
    const onViewFlowgraph = vi.fn()
    let latest: SkiffOSWorkspace = {
      name: '',
      board: '',
      layers: [],
      packageTrees: [],
    }

    function Harness({ buildState }: { buildState: OSEditorBuildState }) {
      const [ws, setWs] = useState<SkiffOSWorkspace>(latest)
      return React.createElement(OSEditorView, {
        workspace: ws,
        buildState,
        onChange: (next) => {
          latest = next
          setWs(next)
        },
        onBuild,
        onViewFlowgraph,
      })
    }

    render(React.createElement(Harness, { buildState: { kind: 'idle' } }))

    const buildButton = screen.getByRole('button', { name: /build/i })
    expect(buildButton.hasAttribute('disabled')).toBe(true)

    await user.type(screen.getByLabelText('OS Config name'), 'Garage Pi')
    await user.selectOptions(screen.getByLabelText('Target board'), 'pi/4')
    expect(buildButton.hasAttribute('disabled')).toBe(false)

    await user.type(screen.getByLabelText('New layer name'), 'spacewave/os')
    await user.click(screen.getByRole('button', { name: /add layer/i }))
    await user.type(screen.getByLabelText('New layer name'), 'apps/home')
    await user.click(screen.getByRole('button', { name: /add layer/i }))

    await user.click(screen.getByLabelText('Move apps/home up'))
    expect(latest.layers?.map((l) => l.name)).toEqual([
      'apps/home',
      'spacewave/os',
    ])

    await user.type(screen.getByLabelText('Package tree key'), 'os/pkg/caddy')
    await user.click(screen.getByRole('button', { name: 'Add package' }))
    expect(latest.packageTrees).toEqual(['os/pkg/caddy'])

    await user.click(screen.getByText('Rehearse in a VM before signing'))
    await user.click(screen.getByText('Require approval before publishing'))
    expect(latest.rehearse).toBe(true)
    expect(latest.requireApproval).toBe(true)

    await user.click(screen.getByRole('button', { name: /view flowgraph/i }))
    expect(onViewFlowgraph).toHaveBeenCalledOnce()

    await user.click(buildButton)
    expect(onBuild).toHaveBeenCalledOnce()
  })
})
