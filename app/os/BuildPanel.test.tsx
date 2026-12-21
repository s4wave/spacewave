import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'

import { BuildMode } from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'

import { BuildPanel } from './BuildPanel.js'
import { initialBuildRun } from './build-run.js'

describe('BuildPanel task states', () => {
  it('formats raw TaskState_ protobuf enum strings cleanly', () => {
    const base = initialBuildRun
    render(
      <BuildPanel
        model={{
          ...base,
          run: {
            runId: 'run-1',
            workspaceRevision: 1n,
            tasks: [
              { name: 'pkg-a', state: 'TaskState_PENDING' },
              { name: 'pkg-b', state: 'TaskState_RUNNING' },
              { name: 'pkg-c', complete: true },
              { name: 'pkg-d', canceled: true },
            ],
          },
        }}
        phase="running"
        presses={new Set(['cancel'])}
        artifacts={[]}
        writer={true}
        savedRevision={1n}
        host="skiffos-thumper"
        mode={BuildMode.GRAPH}
        onMode={() => {}}
        onPlan={() => {}}
        onStart={() => {}}
        onCancel={() => {}}
        onFiles={() => {}}
        onArtifact={() => {}}
        onPromote={() => {}}
        onOpen={() => {}}
      />,
    )
    expect(screen.queryByText(/TaskState_/)).toBeNull()
    expect(screen.getByText('Waiting')).toBeTruthy()
    expect(screen.getByText('Running')).toBeTruthy()
    expect(screen.getByText('Done')).toBeTruthy()
    expect(screen.getByText('Canceled')).toBeTruthy()
  })
})
