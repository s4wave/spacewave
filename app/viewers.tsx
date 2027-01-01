import { lazy } from 'react'

import { BuildRunRecordTypeID } from '@go/github.com/s4wave/spacewave/os/build/service/service_typeid.pb.js'
import type { ObjectViewerComponent } from '@s4wave/web/object/object.js'
import { BUILTIN_VIEWER } from '@s4wave/web/object/viewer-sandbox-policy.js'
import { getBaseObjectViewers } from '@s4wave/web/sdk/app/base-viewers.js'
import { createViewerCatalog } from '@s4wave/web/sdk/app/viewer-catalog.js'
import { getViewersForType } from '@s4wave/web/hooks/viewer-registry.js'

import {
  ForgeJobWizardTypeID,
  ForgeTaskWizardTypeID,
  GitRepoWizardTypeID,
} from './wizard/wizard-types.js'
import { OSWorkspaceWizardTypeID } from './os/os-workspace-wizard.js'

const loadDriveViewer = () => import('@s4wave/app/unixfs/DriveViewer.js')
const loadGitRepoViewer = () => import('@s4wave/app/git/GitRepoViewer.js')
const loadCanvasViewer = () =>
  import('@s4wave/app/canvas/viewer/CanvasViewer.js')

const quickstartViewerPreloaders: Record<string, () => Promise<unknown>> = {
  drive: loadDriveViewer,
  git: loadGitRepoViewer,
  canvas: loadCanvasViewer,
}

// Viewer metadata is available synchronously. Implementations load only when
// ObjectViewerContent renders them within its existing Suspense boundary.
// preloadQuickstartViewer warms the primary viewer chunk while quickstart
// session and space setup run on the worker thread.
export function preloadQuickstartViewer(quickstartId: string): void {
  const load = quickstartViewerPreloaders[quickstartId]
  if (load) {
    void load().catch(() => {})
  }
}

const productObjectViewers: ObjectViewerComponent[] = [
  {
    componentID: 'spacewave.unixfs.viewer',
    typeID: 'unixfs/fs-node',
    name: 'Files',
    category: 'Files',
    // The listing outranks the gallery, which would win the componentID tie.
    defaultForType: true,
    requiresObjectState: false,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      loadDriveViewer().then((module) => ({
        default: module.DriveViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.unixfs.gallery',
    typeID: 'unixfs/fs-node',
    name: 'UnixFS Gallery',
    category: 'Files',
    requiresObjectState: false,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/unixfs/UnixFSGalleryViewer.js').then((module) => ({
        default: module.UnixFSGalleryViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.git.repo',
    typeID: 'git/repo',
    name: 'Git Repo',
    category: 'Code',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      loadGitRepoViewer().then((module) => ({
        default: module.GitRepoViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.git.worktree',
    typeID: 'git/worktree',
    name: 'Git Worktree',
    category: 'Code',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/git/GitWorktreeViewer.js').then((module) => ({
        default: module.GitWorktreeViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.canvas.viewer',
    typeID: 'canvas',
    name: 'Canvas',
    category: 'Layout',
    disablePadding: true,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      loadCanvasViewer().then((module) => ({
        default: module.CanvasViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.forge.task',
    typeID: 'forge/task',
    name: 'Task',
    category: 'Forge',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/forge/ForgeTaskViewer.js').then((module) => ({
        default: module.ForgeTaskViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.forge.job',
    typeID: 'forge/job',
    name: 'Job',
    category: 'Forge',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/forge/ForgeJobViewer.js').then((module) => ({
        default: module.ForgeJobViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.forge.cluster',
    typeID: 'forge/cluster',
    name: 'Cluster',
    category: 'Forge',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/forge/ForgeClusterViewer.js').then((module) => ({
        default: module.ForgeClusterViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.forge.worker',
    typeID: 'forge/worker',
    name: 'Worker',
    category: 'Forge',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/forge/ForgeWorkerViewer.js').then((module) => ({
        default: module.ForgeWorkerViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.forge.pass',
    typeID: 'forge/pass',
    name: 'Pass',
    category: 'Forge',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/forge/ForgePassViewer.js').then((module) => ({
        default: module.ForgePassViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.forge.execution',
    typeID: 'forge/execution',
    name: 'Execution',
    category: 'Forge',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/forge/ForgeExecutionViewer.js').then((module) => ({
        default: module.ForgeExecutionViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.forge.dashboard',
    typeID: 'spacewave/forge/dashboard',
    name: 'Forge Dashboard',
    category: 'Forge',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/forge/ForgeDashboardViewer.js').then((module) => ({
        default: module.ForgeDashboardViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.manifest.viewer',
    typeID: 'bldr/manifest',
    name: 'Manifest',
    category: 'Build',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/manifest/ManifestViewer.js').then((module) => ({
        default: module.ManifestViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.chat.channel',
    typeID: 'spacewave-chat/channel',
    name: 'Chat Channel',
    category: 'Chat',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/chat/ChatChannelViewer.js').then((module) => ({
        default: module.ChatChannelViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.chat.message',
    typeID: 'spacewave-chat/message',
    name: 'Chat Message',
    category: 'Chat',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/chat/ChatMessageViewer.js').then((module) => ({
        default: module.ChatMessageViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.organization.viewer',
    typeID: 'spacewave/organization',
    name: 'Organization',
    category: 'Management',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/org/OrgViewer.js').then((module) => ({
        default: module.OrgViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.secret.viewer',
    typeID: 'spacewave/secret',
    name: 'Secret',
    category: 'Management',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/secret/SecretViewer.js').then((module) => ({
        default: module.SecretViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.kv.store',
    typeID: 'kv/store',
    name: 'Key/Value Store',
    category: 'Data',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/kv/KvStoreViewer.js').then((module) => ({
        default: module.KvStoreViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.prom.dashboard',
    typeID: 'prom/dashboard',
    name: 'Dashboard',
    category: 'Data',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/prom/PromDashboardViewer.js').then((module) => ({
        default: module.PromDashboardViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.prom.target',
    typeID: 'prom/target',
    name: 'Scrape target',
    category: 'Data',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/prom/PromTargetViewer.js').then((module) => ({
        default: module.PromTargetViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.alarm',
    typeID: 'alarm',
    name: 'Alarm',
    category: 'Data',
    requiresObjectState: false,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/alarm/AlarmViewer.js').then((module) => ({
        default: module.AlarmViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.sql.db',
    typeID: 'sql/db',
    name: 'SQL Database',
    category: 'Data',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/sql/SqlDbViewer.js').then((module) => ({
        default: module.SqlDbViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.sql.query',
    typeID: 'sql/query',
    name: 'SQL Query',
    category: 'Data',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/sql/SqlQueryViewer.js').then((module) => ({
        default: module.SqlQueryViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.sql.query-result',
    typeID: 'sql/query-result',
    name: 'SQL Query Result',
    category: 'Data',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/sql/SqlQueryResultViewer.js').then((module) => ({
        default: module.SqlQueryResultViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.sql.schema',
    typeID: 'sql/schema',
    name: 'SQL Schema',
    category: 'Data',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/sql/SqlSchemaViewer.js').then((module) => ({
        default: module.SqlSchemaViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.sql.table-view',
    typeID: 'sql/table-view',
    name: 'SQL Table View',
    category: 'Data',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/sql/SqlTableViewViewer.js').then((module) => ({
        default: module.SqlTableViewViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.sql.workbench',
    typeID: 'sql/workbench',
    name: 'SQL Workbench',
    category: 'Data',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/sql/SqlWorkbenchViewer.js').then((module) => ({
        default: module.SqlWorkbenchViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.device.viewer',
    typeID: 'spacewave/device',
    name: 'Device',
    category: 'Devices',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/device/DeviceViewer.js').then((module) => ({
        default: module.DeviceViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.ssh-host.viewer',
    typeID: 'spacewave/ssh-host',
    name: 'SSH Host',
    category: 'Devices',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/device/SshHostViewer.js').then((module) => ({
        default: module.SshHostViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.computers.viewer',
    typeID: 'spacewave/computers',
    name: 'Computers',
    category: 'Devices',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/device/ComputersDashboardViewer.js').then(
        (module) => ({ default: module.ComputersDashboardViewer }),
      ),
    ),
  },
  {
    componentID: 'spacewave.flowgraph.viewer',
    typeID: 'flowgraph',
    name: 'Flowgraph',
    category: 'Systems',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/flowgraph/FlowgraphViewer.js').then((module) => ({
        default: module.FlowgraphViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.terminal.viewer',
    typeID: 'spacewave/terminal',
    name: 'Terminal',
    category: 'Devices',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/terminal/TerminalViewer.js').then((module) => ({
        default: module.TerminalViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.printer.viewer',
    typeID: 'spacewave/printer',
    name: 'Printer',
    category: 'Devices',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/paper/printer/PrinterViewer.js').then((module) => ({
        default: module.PrinterViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.scanner.viewer',
    typeID: 'spacewave/scanner',
    name: 'Scanner',
    category: 'Devices',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/paper/scanner/ScannerViewer.js').then((module) => ({
        default: module.ScannerViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.camera.viewer',
    typeID: 'spacewave/camera',
    name: 'Camera',
    category: 'Devices',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/camera/CameraViewer.js').then((module) => ({
        default: module.CameraViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.display.viewer',
    typeID: 'spacewave/display',
    name: 'Display',
    category: 'Devices',
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/display/DisplayViewer.js').then((module) => ({
        default: module.DisplayViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.sandbox.viewer',
    typeID: 'spacewave/sandbox',
    name: 'Sandbox',
    category: 'Devices',
    disablePadding: true,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/sandbox/SandboxViewer.js').then((module) => ({
        default: module.SandboxViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.wizard.add-device',
    typeID: 'wizard/device/add',
    name: 'Add Device',
    category: 'Devices',
    requiresObjectState: false,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/device/AddDeviceWizardViewer.js').then((module) => ({
        default: module.AddDeviceWizardViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.wizard.forge-job',
    typeID: ForgeJobWizardTypeID,
    name: 'Job Wizard',
    category: 'Forge',
    requiresObjectState: false,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/wizard/ForgeJobWizardViewer.js').then((module) => ({
        default: module.ForgeJobWizardViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.wizard.forge-task',
    typeID: ForgeTaskWizardTypeID,
    name: 'Task Wizard',
    category: 'Forge',
    requiresObjectState: false,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/wizard/ForgeTaskWizardViewer.js').then((module) => ({
        default: module.ForgeTaskWizardViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.wizard.git-repo',
    typeID: GitRepoWizardTypeID,
    name: 'Git Repo Wizard',
    category: 'Code',
    requiresObjectState: false,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/wizard/GitRepoWizardViewer.js').then((module) => ({
        default: module.GitRepoWizardViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.wizard.intro',
    typeID: 'wizard/intro',
    name: 'New User Intro',
    category: 'System',
    requiresObjectState: false,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/wizard/IntroWizardViewer.js').then((module) => ({
        default: module.IntroWizardViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.wizard.v86',
    typeID: 'wizard/vm/v86',
    name: 'VM Wizard',
    category: 'VM',
    requiresObjectState: false,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/wizard/VmV86WizardViewer.js').then((module) => ({
        default: module.VmV86WizardViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.wizard.os.workspace',
    typeID: OSWorkspaceWizardTypeID,
    name: 'OS Config Wizard',
    category: 'OS',
    requiresObjectState: false,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/os/OSWorkspaceWizardViewer.js').then((module) => ({
        default: module.OSWorkspaceWizardViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.os.workspace',
    typeID: 'os/workspace',
    name: 'OS Editor',
    category: 'OS',
    requiresObjectState: false,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/os/OSWorkspaceViewer.js').then((module) => ({
        default: module.OSWorkspaceViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.os.build.run',
    typeID: BuildRunRecordTypeID,
    name: 'Build run',
    category: 'OS',
    requiresObjectState: false,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/os/BuildRunRecordViewer.js').then((module) => ({
        default: module.BuildRunRecordViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.os.system',
    typeID: 'os/system',
    name: 'Machine OS',
    category: 'OS',
    requiresObjectState: false,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/os/MachineOSViewer.js').then((module) => ({
        default: module.MachineOSViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.os.flash',
    typeID: 'os/release',
    name: 'Flash Spacewave OS',
    category: 'OS',
    requiresObjectState: false,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/os/FlashWizardViewer.js').then((module) => ({
        default: module.FlashWizardViewer,
      })),
    ),
  },
  {
    componentID: 'spacewave.wizard.generic',
    typeID: 'wizard/*',
    name: 'Wizard',
    category: 'System',
    requiresObjectState: false,
    provenance: BUILTIN_VIEWER,
    component: lazy(() =>
      import('@s4wave/app/wizard/WizardViewer.js').then((module) => ({
        default: module.WizardViewer,
      })),
    ),
  },
]

/** getProductObjectViewers returns the product catalog in default selection order. */
export function getProductObjectViewers(): ObjectViewerComponent[] {
  return [...productObjectViewers]
}

/** getObjectViewersForType orders matching product and plugin viewers. */
export function getObjectViewersForType(
  typeID: string,
  dynamicViewers?: ObjectViewerComponent[],
): ObjectViewerComponent[] {
  const all = getAllObjectViewers(dynamicViewers)
  return getViewersForType(typeID, all)
}

/** getAllObjectViewers combines built-in and plugin metadata without loading viewers. */
export function getAllObjectViewers(
  dynamicViewers?: ObjectViewerComponent[],
): ObjectViewerComponent[] {
  return createViewerCatalog({
    base: getBaseObjectViewers(),
    product: getProductObjectViewers(),
    downstream: dynamicViewers ?? [],
  })
}
