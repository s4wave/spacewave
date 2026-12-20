import { useState, type ReactNode } from 'react'
import { LuTrash2 } from 'react-icons/lu'

import type { LayerPlan } from '@go/github.com/s4wave/spacewave/os/workspace/authoring.pb.js'
import {
  DownloadsMode,
  SystemSourceMode,
  type SkiffOSWorkspace,
} from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'

import { LayerBrowser, type LayerBrowserProps } from './LayerBrowser.js'
import { OfflineDownloads, type DownloadsPicker } from './OfflineDownloads.js'
import { fieldClass, iconPressClass, pressClass } from './setup-styles.js'

/** sourceModeLabel names an OS Config's project type. */
function sourceModeLabel(mode: SystemSourceMode | undefined): string {
  switch (mode) {
    case SystemSourceMode.STANDALONE_BUILDROOT:
      return 'Standalone Buildroot'
    case SystemSourceMode.SPACEWAVE_OS:
      return 'Spacewave OS'
    default:
      return 'SkiffOS layers'
  }
}

/**
 * LayerBrowserSlot is the layer browser's source layers, proposal and
 * presses, which the owner of the Worker session supplies.
 */
export type LayerBrowserSlot = Pick<
  LayerBrowserProps,
  | 'importing'
  | 'proposal'
  | 'onPropose'
  | 'onApply'
  | 'onCancel'
  | 'onRetryImport'
>

/** OSSetupFormProps edits the Setup fields of an OS Config draft. */
export interface OSSetupFormProps {
  workspace: SkiffOSWorkspace
  // layerPlan is the Worker's latest merge order; layerPlanStale marks one
  // for an older draft.
  layerPlan?: LayerPlan
  layerPlanStale: boolean
  editable: boolean
  onChange: (next: SkiffOSWorkspace) => void
  // layers drives the layer browser from the Worker session.
  layers: LayerBrowserSlot
  // source is the press or panel that changes the project's source, drawn
  // under the source facts.
  source?: ReactNode
  // systemSources is a Spacewave OS Config's provider section, drawn under
  // its layers.
  systemSources?: ReactNode
  // downloads reads the offline downloads folder the OS Config pins; the
  // section is drawn only when the owner reads the Space for it.
  downloads?: DownloadsPicker
}

/**
 * OSSetupForm edits an OS Config's name, board, chosen layers, packages and
 * build options, and shows the project's pinned sources. Each change is one
 * draft edit; a board or layer change is previewed by the Worker first.
 */
export function OSSetupForm({
  workspace,
  layerPlan,
  layerPlanStale,
  editable,
  onChange,
  layers,
  source,
  systemSources,
  downloads,
}: OSSetupFormProps) {
  // set replaces one field in a new draft.
  function set<K extends keyof SkiffOSWorkspace>(
    key: K,
    value: SkiffOSWorkspace[K],
  ) {
    onChange({ ...workspace, [key]: value })
  }
  const standalone =
    workspace.sourceMode === SystemSourceMode.STANDALONE_BUILDROOT

  return (
    <div className="flex flex-col gap-5 text-xs">
      <label className="flex flex-col gap-1">
        <span className="text-foreground-alt">Name</span>
        <input
          type="text"
          aria-label="OS Config name"
          value={workspace.name ?? ''}
          disabled={!editable}
          onChange={(e) => set('name', e.target.value)}
          placeholder="Garage Pi"
          className={fieldClass}
        />
      </label>

      {standalone ? (
        <p className="text-foreground-alt">
          A standalone Buildroot project has no SkiffOS layers. Its defconfig
          comes from the project source.
        </p>
      ) : (
        <LayerBrowser
          board={workspace.board ?? ''}
          layers={workspace.layers ?? []}
          plan={layerPlan}
          planStale={layerPlanStale}
          editable={editable}
          {...layers}
        />
      )}

      {systemSources}

      <PackagesSection
        packageTrees={workspace.packageTrees ?? []}
        editable={editable}
        onChange={(next) => set('packageTrees', next)}
      />

      <section className="flex flex-col gap-2">
        <h3 className="text-foreground-alt font-medium">Build options</h3>
        <Toggle
          label="Rehearse in a VM before signing"
          checked={workspace.rehearse ?? false}
          disabled={!editable}
          onChange={(v) => set('rehearse', v)}
        />
        <Toggle
          label="Require approval before publishing"
          checked={workspace.requireApproval ?? false}
          disabled={!editable}
          onChange={(v) => set('requireApproval', v)}
        />
        <Toggle
          label="Sealed appliance (omit default shell tools)"
          checked={workspace.sealedAppliance ?? false}
          disabled={!editable}
          onChange={(v) => set('sealedAppliance', v)}
        />
      </section>

      <ProjectSourceFacts workspace={workspace} source={source} />

      {downloads && (
        <details className="flex flex-col gap-2">
          <summary className="text-foreground-alt focus-ring min-h-viewer-press cursor-pointer content-center rounded font-medium">
            Advanced
          </summary>
          <div className="flex flex-col gap-3 pt-2">
            <label className="flex flex-col gap-1">
              <span className="text-foreground-alt">Downloads source</span>
              <select
                aria-label="Downloads mode"
                value={String(effectiveDownloadsMode(workspace))}
                disabled={!editable}
                onChange={(e) =>
                  set('downloadsMode', Number(e.target.value) as DownloadsMode)
                }
                className={fieldClass}
              >
                <option value={String(DownloadsMode.SHARED_CACHE)}>
                  Shared Space cache (default)
                </option>
                <option value={String(DownloadsMode.FIXED_SNAPSHOT)}>
                  Fixed offline snapshot
                </option>
              </select>
            </label>
            {effectiveDownloadsMode(workspace) ===
            DownloadsMode.FIXED_SNAPSHOT ? (
              <OfflineDownloads
                workspace={workspace}
                editable={editable}
                onChange={(next) =>
                  onChange({
                    ...next,
                    downloadsMode: DownloadsMode.FIXED_SNAPSHOT,
                  })
                }
                picker={downloads}
              />
            ) : (
              <p className="text-foreground-alt/70 max-w-prose">
                New archives are verified against pinned package hashes and
                merged into this Space&apos;s growing UnixFS downloads cache.
                Each build plan freezes an immutable snapshot for the offline
                sandbox.
              </p>
            )}
          </div>
        </details>
      )}
    </div>
  )
}

/** effectiveDownloadsMode mirrors the backend default without migrating saved configs. */
function effectiveDownloadsMode(workspace: SkiffOSWorkspace): DownloadsMode {
  if (workspace.downloadsMode) {
    return workspace.downloadsMode
  }
  return workspace.downloadsSourceKey?.trim()
    ? DownloadsMode.FIXED_SNAPSHOT
    : DownloadsMode.SHARED_CACHE
}

// ProjectSourceFacts shows the project's pinned sources and, under them,
// the press or panel that changes the source.
function ProjectSourceFacts(props: {
  workspace: SkiffOSWorkspace
  source?: ReactNode
}) {
  const ws = props.workspace
  const standalone = ws.sourceMode === SystemSourceMode.STANDALONE_BUILDROOT
  return (
    <section className="flex flex-col gap-1">
      <h3 className="text-foreground-alt font-medium">Project source</h3>
      <FactList dense>
        <FactRow label="Project type" value={sourceModeLabel(ws.sourceMode)} />
        <FactRow
          label="Source"
          value={
            (standalone ? ws.buildrootSourceKey : ws.skiffosSourceKey) ?? ''
          }
        />
        {!standalone && (
          <FactRow label="SkiffOS" value={ws.skiffosRevision ?? ''} />
        )}
        <FactRow label="Buildroot" value={ws.buildrootRevision ?? ''} />
        <FactRow label="Linux" value={ws.linuxRevision ?? ''} />
      </FactList>
      {props.source}
    </section>
  )
}

// Toggle is one build option checkbox.
function Toggle(props: {
  label: string
  checked: boolean
  disabled: boolean
  onChange: (v: boolean) => void
}) {
  return (
    <label className="min-h-viewer-row flex items-center gap-2">
      <input
        type="checkbox"
        className="focus-ring"
        checked={props.checked}
        disabled={props.disabled}
        onChange={(e) => props.onChange(e.target.checked)}
      />
      <span>{props.label}</span>
    </label>
  )
}
// PackagesSection adds or removes package trees.
function PackagesSection({
  packageTrees,
  editable,
  onChange,
}: {
  packageTrees: string[]
  editable: boolean
  onChange: (next: string[]) => void
}) {
  const [key, setKey] = useState('')

  // add appends the typed package tree once.
  function add() {
    const k = key.trim()
    if (!k || packageTrees.includes(k)) return
    onChange([...packageTrees, k])
    setKey('')
  }

  return (
    <section className="flex flex-col gap-2">
      <h3 className="text-foreground-alt font-medium">Packages</h3>
      {packageTrees.length === 0 && (
        <p className="text-foreground-alt/60">No packages added.</p>
      )}
      {packageTrees.length > 0 && (
        <ul className="flex flex-col">
          {packageTrees.map((pkg) => (
            <li
              key={pkg}
              className="border-foreground/6 min-h-viewer-row flex items-center justify-between border-b last:border-b-0"
            >
              <span className="font-mono">{pkg}</span>
              {editable && (
                <button
                  type="button"
                  aria-label={`Remove package ${pkg}`}
                  onClick={() =>
                    onChange(packageTrees.filter((p) => p !== pkg))
                  }
                  className={iconPressClass}
                >
                  <LuTrash2 />
                </button>
              )}
            </li>
          ))}
        </ul>
      )}
      {editable && (
        <div className="flex gap-2">
          <input
            type="text"
            aria-label="Package tree key"
            value={key}
            onChange={(e) => setKey(e.target.value)}
            onKeyDown={(e) => e.key === 'Enter' && add()}
            placeholder="os/pkg/tailscale"
            className={`${fieldClass} flex-1`}
          />
          <button
            type="button"
            disabled={!key.trim()}
            onClick={add}
            className={pressClass}
          >
            Add package
          </button>
        </div>
      )}
    </section>
  )
}
