import {
  BuildMode,
  InvalidationReason,
  PreviewAction,
  RunPhase,
  type BuildPreview,
  type BuildRunSnapshot,
} from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'

import {
  buildPhase,
  buildPresses,
  initialBuildRun,
  promoteGranted,
  promoteTarget,
  runArtifacts,
  type BuildRunModel,
} from './build-run.js'
import type { BuildPanelProps } from './BuildPanel.js'

// Fixtures of the Build view for layout tests: one run of saved revision 4
// in each state the view draws differently.

/** buildPreview is a plan that reuses the kernel and builds two packages. */
const buildPreview: BuildPreview = {
  buildCount: 2,
  reuseCount: 1,
  estimatedDurationKnown: true,
  estimatedDurationSeconds: 1260n,
  removedPackages: ['dropbear'],
  requiredDownloads: [
    { packageName: 'busybox', filename: 'busybox-1.37.0.tar.bz2' },
  ],
  assemblySteps: [
    { name: 'rootfs.squashfs', kind: 'filesystem' },
    { name: 'boot image', kind: 'image' },
  ],
  nodes: [
    { name: 'linux', version: '6.12.4', action: PreviewAction.REUSE },
    {
      name: 'busybox',
      version: '1.37.0',
      action: PreviewAction.BUILD,
      reasons: [InvalidationReason.PATCH_CHANGED],
      whyNeeded: [{ packages: ['rootfs', 'busybox'] }],
    },
    {
      name: 'wireguard-tools',
      version: '1.0.20210914',
      action: PreviewAction.BUILD,
      reasons: [InvalidationReason.PACKAGE_INPUT_CHANGED],
      whyNeeded: [{ packages: ['rootfs', 'wireguard-tools'] }],
    },
  ],
}

/** buildSnap is a snapshot of run-1 of saved revision 4. */
export function buildSnap(
  phase: RunPhase,
  extra?: Partial<BuildRunSnapshot>,
): BuildRunSnapshot {
  return {
    runId: 'run-1',
    childSpaceId: 'child-1',
    jobKey: 'job-1',
    workspaceKey: 'os/workspace/lab',
    workspaceRevision: 4n,
    planDigest: 'plan-1',
    inputDigest: 'inputs-1',
    mode: BuildMode.GRAPH,
    deviceKey: 'device/lab',
    workerKey: 'worker/lab',
    preview: buildPreview,
    promoteTargets: ['os/workspace/lab/images'],
    phase,
    ...extra,
  }
}

const tasks = [
  { name: 'linux', taskKey: 't-linux', complete: true, cachedFromTask: 'old' },
  { name: 'busybox', taskKey: 't-busybox', complete: true },
  { name: 'wireguard-tools', taskKey: 't-wg', failed: false },
]

/** BuildFixture names a Build view state the layout tests draw. */
export type BuildFixture =
  | 'planned'
  | 'running'
  | 'lost'
  | 'failed'
  | 'succeeded'
  | 'roles'
  | 'ungranted'

const models: Record<BuildFixture, () => BuildRunModel> = {
  planned: () => shown(buildSnap(RunPhase.PLANNED)),
  running: () => shown(buildSnap(RunPhase.RUNNING, { tasks })),
  // lost is a running build whose watch stopped reconnecting.
  lost: () => ({
    ...shown(buildSnap(RunPhase.RUNNING, { tasks })),
    watchLost: 'connection to the Space closed',
  }),
  failed: () =>
    shown(
      buildSnap(RunPhase.FAILED, {
        tasks,
        failureReason: 'wireguard-tools failed to compile',
        outcome: {
          case: 'failed',
          value: {
            reason: 'make exited with status 2',
            failedTaskName: 'wireguard-tools',
            failedTaskKey: 't-wg',
            logTail: [
              'CC src/wg.o',
              'src/wg.c:42: error: unknown type name wg_peer_t',
              'make: *** [Makefile:12: src/wg.o] Error 2',
            ],
          },
        },
      }),
    ),
  succeeded: () => ({
    ...shown(
      buildSnap(RunPhase.SUCCEEDED, {
        tasks,
        outputsVerified: true,
        artifacts: [
          {
            name: 'images',
            entryCount: 2,
            totalBytes: 48_234_496n,
            digest: 'sha256-images',
            entries: [],
          },
        ],
        outcome: { case: 'succeeded', value: { verifiedArtifactCount: 1 } },
      }),
    ),
    files: {
      kind: 'read',
      verified: true,
      manifest: {
        name: 'images',
        entries: [
          { path: 'rootfs.squashfs', size: 41_943_040n },
          { path: 'bzImage', size: 6_291_456n },
          { path: 'current', symlinkTarget: 'bzImage' },
        ],
      },
    },
    promotion: { kind: 'promoted', target: 'os/workspace/lab/images' },
  }),
  // roles is a Spacewave OS run showing its copied base root output.
  roles: () => ({
    ...shown(
      buildSnap(RunPhase.SUCCEEDED, {
        tasks,
        outputsVerified: true,
        promoteTargets: [
          'os/workspace/lab/images',
          'os/workspace/lab/roles/base_root',
        ],
        artifacts: [
          { name: 'images', entryCount: 2, totalBytes: 48_234_496n },
          { name: 'role:base_root', entryCount: 3, totalBytes: 9_437_184n },
          { name: 'role:initramfs_inputs', entryCount: 1, totalBytes: 4096n },
        ],
        outcome: {
          case: 'succeeded',
          value: { primaryOutputTree: 'images', verifiedArtifactCount: 3 },
        },
      }),
    ),
    artifact: 'role:base_root',
    files: {
      kind: 'read',
      verified: true,
      manifest: {
        name: 'role:base_root',
        entries: [
          { path: 'etc/os-release', size: 512n },
          { path: 'usr/bin/busybox', size: 1_048_576n },
          { path: 'bin', symlinkTarget: 'usr/bin' },
        ],
      },
    },
    promotion: { kind: 'promoted', target: 'os/workspace/lab/roles/base_root' },
  }),
  // ungranted shows a role output of a run planned before roles had grants.
  ungranted: () => ({
    ...shown(
      buildSnap(RunPhase.SUCCEEDED, {
        tasks,
        outputsVerified: true,
        artifacts: [
          { name: 'images', entryCount: 2, totalBytes: 48_234_496n },
          { name: 'role:base_root', entryCount: 3, totalBytes: 9_437_184n },
        ],
        outcome: {
          case: 'succeeded',
          value: { primaryOutputTree: 'images', verifiedArtifactCount: 2 },
        },
      }),
    ),
    artifact: 'role:base_root',
  }),
}

// shown is the model showing snapshot s of a run the editor remembers.
function shown(s: BuildRunSnapshot): BuildRunModel {
  return {
    ...initialBuildRun,
    ref: { runId: 'run-1', childSpaceId: 'child-1', jobKey: 'job-1' },
    run: s,
  }
}

/** buildPanelProps are a writer's Build view props for fixture f. */
export function buildPanelProps(f: BuildFixture): BuildPanelProps {
  const model = models[f]()
  const phase = buildPhase(model, 4n)
  const gate = {
    service: true,
    writer: true,
    saved: true,
    deviceKey: 'device/lab',
  }
  const none = () => {}
  // Presses and target follow OSBuildView: an ungranted tree offers no copy.
  const presses = buildPresses(model, phase, gate)
  const target = promoteTarget('os/workspace/lab', model.artifact)
  if (!promoteGranted(model.run, target)) presses.delete('promote')
  return {
    model,
    phase,
    savedRevision: 4n,
    presses,
    writer: true,
    devices: {
      state: 'loaded',
      items: [{ key: 'device/lab', label: 'Lab workstation', worker: true }],
    },
    deviceKey: 'device/lab',
    mode: BuildMode.GRAPH,
    artifacts: runArtifacts(model.run),
    target,
    onDevice: none,
    onMode: none,
    onPlan: none,
    onStart: none,
    onCancel: none,
    onArtifact: none,
    onFiles: none,
    onPromote: none,
    onOpen: none,
    onReconnect: model.watchLost ? none : undefined,
  }
}
