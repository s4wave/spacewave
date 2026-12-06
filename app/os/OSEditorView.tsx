import { useState } from 'react'
import {
  LuArrowDown,
  LuArrowUp,
  LuCpu,
  LuGitBranch,
  LuPlay,
  LuPlus,
  LuTrash2,
} from 'react-icons/lu'

import type {
  SkiffOSLayer,
  SkiffOSWorkspace,
} from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'

const COMMON_BOARDS = ['pi/4', 'virt/qemu', 'intel/x64']

/** OSEditorBuildState models the build lifecycle shown in the OS Editor. */
export type OSEditorBuildState =
  | { kind: 'idle' }
  | { kind: 'building'; step?: string }
  | { kind: 'succeeded'; revision: string }
  | { kind: 'failed'; message: string }

export interface OSEditorViewProps {
  workspace: SkiffOSWorkspace
  buildState: OSEditorBuildState
  onChange: (next: SkiffOSWorkspace) => void
  onBuild: () => void
  onViewFlowgraph: () => void
}

function OSBuildStatusBanner({
  buildState,
}: {
  buildState: OSEditorBuildState
}) {
  switch (buildState.kind) {
    case 'idle':
      return null
    case 'building':
      return (
        <div role="status" className="rounded border px-3 py-2 text-xs">
          Building OS image
          {buildState.step ? `: ${buildState.step}` : '…'}
        </div>
      )
    case 'succeeded':
      return (
        <div role="status" className="rounded border px-3 py-2 text-xs">
          Build complete: {buildState.revision}
        </div>
      )
    case 'failed':
      return (
        <div role="alert" className="rounded border px-3 py-2 text-xs">
          Build failed: {buildState.message}
        </div>
      )
  }
}

function OSLayersSection({
  layers,
  onChange,
}: {
  layers: SkiffOSLayer[]
  onChange: (next: SkiffOSLayer[]) => void
}) {
  const [layerName, setLayerName] = useState('')
  const [layerSource, setLayerSource] = useState('')

  function addLayer() {
    const trimmedName = layerName.trim()
    if (!trimmedName) return
    onChange([
      ...layers,
      { name: trimmedName, sourceObjectKey: layerSource.trim() },
    ])
    setLayerName('')
    setLayerSource('')
  }

  function moveLayer(index: number, delta: -1 | 1) {
    const target = index + delta
    if (target < 0 || target >= layers.length) return
    const next = [...layers]
    const [item] = next.splice(index, 1)
    next.splice(target, 0, item)
    onChange(next)
  }

  function removeLayer(index: number) {
    onChange(layers.filter((_, i) => i !== index))
  }

  return (
    <section className="flex flex-col gap-2">
      <h3 className="text-xs font-medium">Layers</h3>
      {layers.length === 0 ? (
        <p className="text-xs opacity-70">No layers added yet.</p>
      ) : (
        <ul className="flex flex-col gap-1">
          {layers.map((layer, index) => (
            <li
              key={`${layer.name ?? ''}:${layer.sourceObjectKey ?? ''}:${layer.subpath ?? ''}`}
              className="flex items-center justify-between gap-2 rounded border px-2.5 py-1.5"
            >
              <div className="min-w-0">
                <div className="font-medium">{layer.name}</div>
                {layer.sourceObjectKey && (
                  <div className="truncate text-xs opacity-70">
                    {layer.sourceObjectKey}
                  </div>
                )}
              </div>
              <div className="flex items-center gap-1">
                <button
                  type="button"
                  aria-label={`Move ${layer.name} up`}
                  disabled={index === 0}
                  onClick={() => moveLayer(index, -1)}
                  className="hover:bg-foreground/5 rounded p-1 disabled:opacity-30"
                >
                  <LuArrowUp />
                </button>
                <button
                  type="button"
                  aria-label={`Move ${layer.name} down`}
                  disabled={index === layers.length - 1}
                  onClick={() => moveLayer(index, 1)}
                  className="hover:bg-foreground/5 rounded p-1 disabled:opacity-30"
                >
                  <LuArrowDown />
                </button>
                <button
                  type="button"
                  aria-label={`Remove ${layer.name}`}
                  onClick={() => removeLayer(index)}
                  className="hover:bg-foreground/5 rounded p-1"
                >
                  <LuTrash2 />
                </button>
              </div>
            </li>
          ))}
        </ul>
      )}
      <div className="flex flex-wrap gap-2">
        <input
          type="text"
          aria-label="New layer name"
          value={layerName}
          onChange={(e) => setLayerName(e.target.value)}
          placeholder="spacewave/os"
          className="min-w-36 flex-1 rounded border bg-transparent px-2 py-1 text-xs"
        />
        <input
          type="text"
          aria-label="New layer source"
          value={layerSource}
          onChange={(e) => setLayerSource(e.target.value)}
          placeholder="Source object key (optional)"
          className="min-w-44 flex-1 rounded border bg-transparent px-2 py-1 text-xs"
        />
        <button
          type="button"
          disabled={!layerName.trim()}
          onClick={addLayer}
          className="hover:bg-foreground/5 rounded border px-2.5 py-1 text-xs disabled:opacity-40"
        >
          <span className="inline-flex items-center gap-1">
            <LuPlus />
            Add layer
          </span>
        </button>
      </div>
    </section>
  )
}

function OSPackagesSection({
  packageTrees,
  onChange,
}: {
  packageTrees: string[]
  onChange: (next: string[]) => void
}) {
  const [packageKey, setPackageKey] = useState('')

  function addPackageTree() {
    const trimmed = packageKey.trim()
    if (!trimmed || packageTrees.includes(trimmed)) return
    onChange([...packageTrees, trimmed])
    setPackageKey('')
  }

  return (
    <section className="flex flex-col gap-2">
      <h3 className="text-xs font-medium">Packages</h3>
      {packageTrees.length > 0 && (
        <ul className="flex flex-col gap-1">
          {packageTrees.map((pkg) => (
            <li
              key={pkg}
              className="flex items-center justify-between rounded border px-2.5 py-1 text-xs"
            >
              <span>{pkg}</span>
              <button
                type="button"
                aria-label={`Remove package ${pkg}`}
                onClick={() => onChange(packageTrees.filter((p) => p !== pkg))}
                className="hover:bg-foreground/5 rounded p-1"
              >
                <LuTrash2 />
              </button>
            </li>
          ))}
        </ul>
      )}
      <div className="flex gap-2">
        <input
          type="text"
          aria-label="Package tree key"
          value={packageKey}
          onChange={(e) => setPackageKey(e.target.value)}
          placeholder="os/pkg/tailscale"
          className="flex-1 rounded border bg-transparent px-2 py-1 text-xs"
        />
        <button
          type="button"
          disabled={!packageKey.trim()}
          onClick={addPackageTree}
          className="hover:bg-foreground/5 rounded border px-2.5 py-1 text-xs disabled:opacity-40"
        >
          Add package
        </button>
      </div>
    </section>
  )
}

/** OSEditorView edits a SkiffOSWorkspace proto directly and triggers builds. */
export function OSEditorView({
  workspace,
  buildState,
  onChange,
  onBuild,
  onViewFlowgraph,
}: OSEditorViewProps) {
  const canBuild =
    Boolean(workspace.name?.trim()) &&
    Boolean(workspace.board?.trim()) &&
    buildState.kind !== 'building'

  function updateField<K extends keyof SkiffOSWorkspace>(
    key: K,
    value: SkiffOSWorkspace[K],
  ) {
    onChange({ ...workspace, [key]: value })
  }

  return (
    <div className="bg-background-primary flex h-full min-h-0 flex-col gap-4 overflow-y-auto p-4 text-sm">
      <div className="flex items-center justify-between gap-2 border-b pb-3">
        <div className="flex items-center gap-2 font-medium">
          <LuCpu />
          <span>OS Config</span>
        </div>
        <div className="flex items-center gap-2">
          <button
            type="button"
            className="hover:bg-foreground/5 rounded border px-2.5 py-1 text-xs"
            onClick={onViewFlowgraph}
          >
            <span className="inline-flex items-center gap-1">
              <LuGitBranch />
              View Flowgraph
            </span>
          </button>
          <button
            type="button"
            disabled={!canBuild}
            className="bg-foreground text-background rounded px-3 py-1 text-xs disabled:opacity-40"
            onClick={onBuild}
          >
            <span className="inline-flex items-center gap-1">
              <LuPlay />
              {buildState.kind === 'building' ? 'Building…' : 'Build'}
            </span>
          </button>
        </div>
      </div>

      <OSBuildStatusBanner buildState={buildState} />

      <div className="grid gap-3 sm:grid-cols-2">
        <label className="flex flex-col gap-1">
          <span className="text-xs font-medium">Name</span>
          <input
            type="text"
            aria-label="OS Config name"
            value={workspace.name ?? ''}
            onChange={(e) => updateField('name', e.target.value)}
            placeholder="Garage Pi"
            className="rounded border bg-transparent px-2 py-1"
          />
        </label>

        <label className="flex flex-col gap-1">
          <span className="text-xs font-medium">Board</span>
          <select
            aria-label="Target board"
            value={workspace.board ?? ''}
            onChange={(e) => updateField('board', e.target.value)}
            className="rounded border bg-transparent px-2 py-1"
          >
            <option value="">Select a board</option>
            {COMMON_BOARDS.map((b) => (
              <option key={b} value={b}>
                {b}
              </option>
            ))}
            {workspace.board && !COMMON_BOARDS.includes(workspace.board) && (
              <option value={workspace.board}>{workspace.board}</option>
            )}
          </select>
        </label>
      </div>

      <OSLayersSection
        layers={workspace.layers ?? []}
        onChange={(next) => updateField('layers', next)}
      />

      <OSPackagesSection
        packageTrees={workspace.packageTrees ?? []}
        onChange={(next) => updateField('packageTrees', next)}
      />

      <section className="flex flex-col gap-2 border-t pt-3">
        <h3 className="text-xs font-medium">Build options</h3>
        <label className="flex items-center gap-2 text-xs">
          <input
            type="checkbox"
            checked={Boolean(workspace.rehearse)}
            onChange={(e) => updateField('rehearse', e.target.checked)}
          />
          <span>Rehearse in a VM before signing</span>
        </label>
        <label className="flex items-center gap-2 text-xs">
          <input
            type="checkbox"
            checked={Boolean(workspace.requireApproval)}
            onChange={(e) => updateField('requireApproval', e.target.checked)}
          />
          <span>Require approval before publishing</span>
        </label>
        <label className="flex items-center gap-2 text-xs">
          <input
            type="checkbox"
            checked={Boolean(workspace.sealedAppliance)}
            onChange={(e) => updateField('sealedAppliance', e.target.checked)}
          />
          <span>Sealed appliance (omit default shell tools)</span>
        </label>
      </section>
    </div>
  )
}
