import { ClientResourceRef } from '@aptre/bldr-sdk/resource/client.js'
import { Resource } from '@aptre/bldr-sdk/resource/resource.js'

import {
  SpaceResourceService,
  SpaceResourceServiceClient,
} from './space_srpc.pb.js'
import { Engine } from '../world/engine.js'
import { EngineWorldState } from '../world/engine-state.js'
import { SpaceContents } from './contents.js'
import { PluginFrontend } from './plugin-frontend.js'
import {
  putSecret,
  type PutSecretRequest,
  type PutSecretResponse,
} from './put-secret.js'
import {
  BuildSpacePluginRequest,
  BuildSpacePluginResponse,
  ConfirmRecoverySharesRequest,
  ConfirmRecoverySharesResponse,
  CreateRecoverySharesResponse,
  CreateSecretRequest,
  CreateSecretResponse,
  DeleteSecretRequest,
  DeleteSecretResponse,
  ExecuteQuorumRecoveryRequest,
  ExecuteQuorumRecoveryResponse,
  FetchPluginRepositoryRequest,
  FetchPluginRepositoryResponse,
  QuorumHealthState,
  ResetFolderRootResponse,
  SetSpaceBackfillResponse,
  SetSpaceControlResponse,
  SetSpaceSequencerResponse,
  SpaceBackfillState,
  SpaceControl,
  SpaceSequencer,
  SpaceSharingState,
  SpaceState,
  UpdatePluginRepositoryRequest,
  UpdatePluginRepositoryResponse,
  ValidatePluginRepositoryRequest,
  ValidatePluginRepositoryResponse,
  WatchQuorumHealthRequest,
  WatchSpaceBackfillRequest,
  WatchSpaceSharingStateRequest,
  WatchSpaceStateRequest,
  WriteSecretPayloadRequest,
  WriteSecretPayloadResponse,
} from './space.pb.js'

// Space is a World (Engine) wrapped into a SharedObject which contains objects.
//
// The objects are rendered by type-specific frontend components.
export class Space extends Resource {
  private service: SpaceResourceService

  constructor(resourceRef: ClientResourceRef) {
    super(resourceRef)
    this.service = new SpaceResourceServiceClient(resourceRef.client)
  }

  // watchSpaceState watches the SpaceState for the component.
  public watchSpaceState(
    req?: WatchSpaceStateRequest,
    abortSignal?: AbortSignal,
  ): AsyncIterable<SpaceState> {
    return this.service.WatchSpaceState(req ?? {}, abortSignal)
  }

  // watchSpaceSharingState watches the sharing snapshot for the space.
  public watchSpaceSharingState(
    req?: WatchSpaceSharingStateRequest,
    abortSignal?: AbortSignal,
  ): AsyncIterable<SpaceSharingState> {
    return this.service.WatchSpaceSharingState(req ?? {}, abortSignal)
  }

  // watchSpaceBackfill watches this device's backfill choice for the space.
  public watchSpaceBackfill(
    req?: WatchSpaceBackfillRequest,
    abortSignal?: AbortSignal,
  ): AsyncIterable<SpaceBackfillState> {
    return this.service.WatchSpaceBackfill(req ?? {}, abortSignal)
  }

  // setSpaceBackfill chooses whether this device copies the whole space into
  // its local store in the background.
  public async setSpaceBackfill(
    backfill: boolean,
    abortSignal?: AbortSignal,
  ): Promise<SetSpaceBackfillResponse> {
    return await this.service.SetSpaceBackfill({ backfill }, abortSignal)
  }

  // resetFolderRoot records the file system the linked folder at the absolute
  // path folder on this device is on now as the one it is linked on. A link
  // stopped because its root changed resumes with a full sync.
  public async resetFolderRoot(
    folder: string,
    abortSignal?: AbortSignal,
  ): Promise<ResetFolderRootResponse> {
    return await this.service.ResetFolderRoot({ folder }, abortSignal)
  }

  // accessWorld accesses the Engine associated with the space.
  // Returns an Engine resource, used for creating transactions.
  // For convenience methods that auto-manage transactions, use accessWorldState.
  public async accessWorld(abortSignal?: AbortSignal): Promise<Engine> {
    const response = await this.service.AccessWorld({}, abortSignal)
    return this.resourceRef.createResource(response.resourceId ?? 0, Engine)
  }

  // mountSpaceContents activates plugins for the space and returns a
  // sub-resource for monitoring plugin status.
  public async mountSpaceContents(
    abortSignal?: AbortSignal,
  ): Promise<SpaceContents> {
    const response = await this.service.MountSpaceContents({}, abortSignal)
    return this.resourceRef.createResource(
      response.resourceId ?? 0,
      SpaceContents,
    )
  }

  // addSpacePlugin adds a plugin manifest ID to the Space settings plugin list.
  // The Space contents state re-projects to reflect the new plugin lifecycle.
  public async addSpacePlugin(
    pluginId: string,
    manifestKey?: string,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.AddSpacePlugin({ pluginId, manifestKey }, abortSignal)
  }

  // importSpacePlugin copies the newest build of a plugin for each platform
  // from another mounted Space into this one. Add it with addSpacePlugin.
  public async importSpacePlugin(
    sourceSpaceResourceId: number,
    pluginId: string,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.ImportSpacePlugin(
      { sourceSpaceResourceId, pluginId },
      abortSignal,
    )
  }

  // removeSpacePlugin removes a plugin manifest ID from the Space settings
  // plugin list. The Space contents state re-projects after removal.
  public async removeSpacePlugin(
    pluginId: string,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.RemoveSpacePlugin({ pluginId }, abortSignal)
  }

  // buildSpacePlugin queues an immutable source snapshot on a registered device.
  // The returned Forge Job and Task own progress, cancellation, logs, and outputs.
  public async buildSpacePlugin(
    request: BuildSpacePluginRequest,
    abortSignal?: AbortSignal,
  ): Promise<BuildSpacePluginResponse> {
    return this.service.BuildSpacePlugin(request, abortSignal)
  }

  // fetchPluginRepository queues a Forge Job on a registered device that clones
  // a GitHub repository at depth one, or fetches its newest commit when the
  // Space already holds it. The worktree stays on its pinned commit.
  public async fetchPluginRepository(
    request: FetchPluginRepositoryRequest,
    abortSignal?: AbortSignal,
  ): Promise<FetchPluginRepositoryResponse> {
    return this.service.FetchPluginRepository(request, abortSignal)
  }

  // validatePluginRepository evaluates a fetched repository's checked-out
  // commit without running its code, and returns the plugins it declares, its
  // pinned dependencies, and the reason for each refusal.
  public async validatePluginRepository(
    request: ValidatePluginRepositoryRequest,
    abortSignal?: AbortSignal,
  ): Promise<ValidatePluginRepositoryResponse> {
    return this.service.ValidatePluginRepository(request, abortSignal)
  }

  // updatePluginRepository checks out the commit the last fetch moved
  // refs/remotes/origin/HEAD to, replacing the repository's workdir. The
  // request names that commit; the call is refused if it has moved since.
  public async updatePluginRepository(
    request: UpdatePluginRepositoryRequest,
    abortSignal?: AbortSignal,
  ): Promise<UpdatePluginRepositoryResponse> {
    return this.service.UpdatePluginRepository(request, abortSignal)
  }

  /** openPluginFrontend retains live source on the selected native device. */
  public async openPluginFrontend(
    request: BuildSpacePluginRequest,
    abortSignal?: AbortSignal,
  ): Promise<PluginFrontend> {
    const response = await this.service.OpenPluginFrontend(request, abortSignal)
    return new PluginFrontend(
      this.resourceRef.createRef(response.resourceId ?? 0),
      response.executionKey ?? '',
    )
  }

  // createSecret creates a redacted Secret world object plus its nested
  // payload SharedObject through the mounted Space resource.
  public async createSecret(
    request: CreateSecretRequest,
    abortSignal?: AbortSignal,
  ): Promise<CreateSecretResponse> {
    return await this.service.CreateSecret(request, abortSignal)
  }

  // writeSecretPayload replaces an existing Secret's payload under the
  // mounted session's writer grant, keeping the Secret and its grants.
  public async writeSecretPayload(
    request: WriteSecretPayloadRequest,
    abortSignal?: AbortSignal,
  ): Promise<WriteSecretPayloadResponse> {
    return await this.service.WriteSecretPayload(request, abortSignal)
  }

  // putSecret creates a Secret, or replaces the payload of the one at the key,
  // in one call. A replacement keeps the Secret and its grants, so
  // request.readerPublicKeyPem and participantRole only take effect when the
  // Secret is new. It never deletes, so no moment has no Secret at the key. An
  // existing object that is not a Secret of request.kind is refused.
  public async putSecret(
    request: PutSecretRequest,
    abortSignal?: AbortSignal,
  ): Promise<PutSecretResponse> {
    return await putSecret(
      {
        objectExists: async (objectKey, signal) => {
          using world = await this.accessWorldState(false, signal)
          using obj = await world.getObject(objectKey, signal)
          return obj !== null
        },
        createSecret: (req, signal) => this.createSecret(req, signal),
        writeSecretPayload: (req, signal) =>
          this.writeSecretPayload(req, signal),
      },
      request,
      abortSignal,
    )
  }

  // deleteSecret deletes a Secret: its nested payload SharedObject, then its
  // World object. An interrupted delete leaves the Secret named, and calling
  // it again completes it.
  public async deleteSecret(
    request: DeleteSecretRequest,
    abortSignal?: AbortSignal,
  ): Promise<DeleteSecretResponse> {
    return await this.service.DeleteSecret(request, abortSignal)
  }

  // setSpaceSequencer chooses who orders the Space's edits: an owner under
  // owner control, or a voter asking the group under group control.
  public async setSpaceSequencer(
    sequencer: SpaceSequencer,
    abortSignal?: AbortSignal,
  ): Promise<SetSpaceSequencerResponse> {
    return await this.service.SetSpaceSequencer({ sequencer }, abortSignal)
  }

  // setSpaceControl chooses who controls the Space: an owner hands control to
  // the group, and a voter asks the group to return it to the owner.
  public async setSpaceControl(
    control: SpaceControl,
    abortSignal?: AbortSignal,
  ): Promise<SetSpaceControlResponse> {
    return await this.service.SetSpaceControl({ control }, abortSignal)
  }

  // approveSpaceChange agrees, as a voter, to a change another voter asked
  // the group for.
  public async approveSpaceChange(
    hash: Uint8Array,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.ApproveSpaceChange({ hash }, abortSignal)
  }

  // watchQuorumHealth streams quorum reachability and Shamir recovery envelope
  // status for this Space without polling.
  public watchQuorumHealth(
    req?: WatchQuorumHealthRequest,
    abortSignal?: AbortSignal,
  ): AsyncIterable<QuorumHealthState> {
    return this.service.WatchQuorumHealth(req ?? {}, abortSignal)
  }

  // executeQuorumRecovery unlocks the Space's Shamir recovery envelope in Go
  // using the supplied threshold share codes and restores control/roster authority.
  public async executeQuorumRecovery(
    request: ExecuteQuorumRecoveryRequest,
    abortSignal?: AbortSignal,
  ): Promise<ExecuteQuorumRecoveryResponse> {
    return await this.service.ExecuteQuorumRecovery(request, abortSignal)
  }

  // createRecoveryShares makes new recovery shares for the owner to save. They
  // work once confirmRecoveryShares accepts them.
  public async createRecoveryShares(
    abortSignal?: AbortSignal,
  ): Promise<CreateRecoverySharesResponse> {
    return await this.service.CreateRecoveryShares({}, abortSignal)
  }

  // confirmRecoveryShares puts new recovery shares in use once shares read back
  // from the owner's copy open their envelope.
  public async confirmRecoveryShares(
    request: ConfirmRecoverySharesRequest,
    abortSignal?: AbortSignal,
  ): Promise<ConfirmRecoverySharesResponse> {
    return await this.service.ConfirmRecoveryShares(request, abortSignal)
  }

  // accessWorldState accesses the Engine as a WorldState-like interface.
  // accessWorldState automatically creates short-lived transactions for each
  // operation. accessWorldState is the recommended API for most use cases.
  public async accessWorldState(
    write: boolean = true,
    abortSignal?: AbortSignal,
  ): Promise<EngineWorldState> {
    const engine = await this.accessWorld(abortSignal)
    return new EngineWorldState(engine, write, true)
  }
}
