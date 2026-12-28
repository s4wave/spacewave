import { useState } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { Device } from '@s4wave/sdk/device/device.pb.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import { Field } from '@s4wave/web/ui/Field.js'
import { fieldClass, fieldLabelClass } from '@s4wave/web/ui/field-classes.js'

import type { GraphNode } from './flowgraphGraph.js'
import {
  nodeSettings,
  parsePairs,
  settingsEdit,
  takesLabels,
  takesSubgraph,
  type NodeSettings,
  type SettingsPairs,
} from './flowgraphNodeEdit.js'
import type { FlowgraphEditor } from './useFlowgraphEditor.js'

/**
 * FlowgraphNodeSettings edits the object a node is bound to, the Device it runs
 * on or the labels it needs, a Step's subgraph and its parameters. Save writes
 * them as one edit.
 */
export function FlowgraphNodeSettings({
  node,
  revision,
  world,
  editor,
}: {
  node: GraphNode
  // revision is the graph revision node was read from.
  revision: bigint
  world: Resource<IWorldState>
  editor: FlowgraphEditor
}) {
  // Hold a draft from the first change, with the node and revision it was
  // filled from. Without a draft the form follows the live node.
  const [draft, setDraft] = useState<{
    settings: NodeSettings
    node: GraphNode
    revision: bigint
  } | null>(null)
  const settings = draft?.settings ?? nodeSettings(node)
  const change = (fields: Partial<NodeSettings>) =>
    setDraft({
      node: draft?.node ?? node,
      revision: draft?.revision ?? revision,
      settings: { ...settings, ...fields },
    })
  const labels = parsePairs(settings.labels)
  const parameters = parsePairs(settings.parameters)
  const pairs: SettingsPairs | null =
    'error' in labels || 'error' in parameters
      ? null
      : { labels: labels.pairs, parameters: parameters.pairs }

  const save = async () => {
    if (!draft || !pairs) return
    const saved = await editor.apply(
      settingsEdit(draft.node, settings, pairs, draft.revision),
    )
    if (saved) setDraft(null)
  }
  return (
    <form
      aria-label="Node settings"
      className="flex flex-col gap-3"
      onSubmit={(e) => {
        e.preventDefault()
        void save()
      }}
    >
      <Field
        label="Object"
        variant="mono"
        value={settings.objectKey}
        placeholder="fs/files"
        onChange={(e) => change({ objectKey: e.target.value })}
      />
      {takesSubgraph(node) ? (
        <Field
          label="Subgraph"
          variant="mono"
          value={settings.subgraph}
          placeholder="flowgraph/review"
          onChange={(e) => change({ subgraph: e.target.value })}
        />
      ) : null}
      <DeviceField
        world={world}
        value={settings.deviceKey}
        onChange={(deviceKey) => change({ deviceKey })}
      />
      {takesLabels(node) ? (
        <PairsField
          label="Needs labels"
          placeholder="gpu=true"
          value={settings.labels}
          error={'error' in labels ? labels.error : null}
          onChange={(text) => change({ labels: text })}
        />
      ) : null}
      <PairsField
        label="Parameters"
        placeholder="name=value"
        value={settings.parameters}
        error={'error' in parameters ? parameters.error : null}
        onChange={(text) => change({ parameters: text })}
      />
      {draft ? (
        <div className="flex gap-2">
          <button
            type="submit"
            disabled={editor.busy || !pairs}
            className={settingsPress}
          >
            Save
          </button>
          <button
            type="button"
            onClick={() => setDraft(null)}
            className={settingsPress}
          >
            Discard
          </button>
        </div>
      ) : null}
    </form>
  )
}

// settingsPress is a compact bordered press under the form.
const settingsPress =
  'focus-ring border-foreground/12 text-foreground-alt hover:bg-foreground/6 hover:text-foreground h-7 rounded border px-3 font-medium transition-colors disabled:opacity-50'

// PairsField is a text area of one key=value per line.
function PairsField({
  label,
  placeholder,
  value,
  error,
  onChange,
}: {
  label: string
  placeholder: string
  value: string
  // error says which line is not a pair, or is null.
  error: string | null
  onChange: (text: string) => void
}) {
  return (
    <label className="block">
      <span className={fieldLabelClass}>{label}</span>
      <textarea
        rows={2}
        value={value}
        placeholder={placeholder}
        aria-invalid={error !== null}
        onChange={(e) => onChange(e.target.value)}
        className={`${fieldClass} h-auto resize-y py-1.5 font-mono`}
      />
      {error !== null ? (
        <span role="alert" className="text-error-text">
          {error}
        </span>
      ) : null}
    </label>
  )
}

// DeviceField picks one of the Space's Devices, or none.
function DeviceField({
  world,
  value,
  onChange,
}: {
  world: Resource<IWorldState>
  value: string
  onChange: (deviceKey: string) => void
}) {
  const devices = useWorldQuery(
    world,
    async (state, signal) => {
      const keys = await state.listObjectsWithType(DeviceTypeID, signal)
      if (keys.length === 0) return []
      const bodies = await state.getObjectBodies(keys, signal)
      return bodies.map((body, i) => ({
        key: keys[i]!,
        label: (body.body && Device.fromBinary(body.body).label) || keys[i]!,
      }))
    },
    [],
  )
  const listed = devices.value ?? []
  return (
    <label className="block">
      <span className={fieldLabelClass}>Device</span>
      <select
        value={value}
        onChange={(e) => onChange(e.target.value)}
        className={fieldClass}
      >
        <option value="">None</option>
        {value && !listed.some((d) => d.key === value) ? (
          <option value={value}>{value}</option>
        ) : null}
        {listed.map((device) => (
          <option key={device.key} value={device.key}>
            {device.label}
          </option>
        ))}
      </select>
    </label>
  )
}
