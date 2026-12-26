import { ClientResourceRef } from '@aptre/bldr-sdk/resource/client.js'
import { Resource } from '@aptre/bldr-sdk/resource/resource.js'
import { SharedStreams } from '@aptre/bldr-sdk/resource/shared-streams.js'
import {
  SessionResourceService,
  SessionResourceServiceClient,
} from './session_srpc.pb.js'
import {
  AcceptLocalPairingAnswerResponse,
  AcceptLocalPairingOfferResponse,
  AccessSessionStateAtomRequest,
  AddStorageBackendRequest,
  AddStorageBackendResponse,
  ApproveSpaceLinkRequest,
  ApproveSpaceLinkResponse,
  RetireDeviceRequest,
  RetireDeviceResponse,
  CheckStorageBackendRequest,
  CheckStorageBackendResponse,
  CompletePairingRequest,
  CreateLocalPairingOfferResponse,
  CreateSpaceInviteRequest,
  CreateSpaceInviteResponse,
  CreateSpaceRequest,
  CreateSpaceResponse,
  ConfirmPairingResponse,
  EnsureDeveloperSpaceResponse,
  GetSessionInfoResponse,
  GetTransferInventoryResponse,
  GetTransferStatusResponse,
  JoinSpaceViaInviteResponse,
  LeaveSpaceResponse,
  ListSpaceInvitesResponse,
  ListSpaceParticipantsResponse,
  RemoveSpaceParticipantsResponse,
  RenameSpaceRequest,
  ResolveSpaceJoinRequestResponse,
  MountSharedObjectRequest,
  MoveSpaceStorageResponse,
  RevokeSpaceInviteResponse,
  SetDisplayNameResponse,
  SetKeepLinkedCopiesResponse,
  StartNearbyPairingRequest,
  StartNearbyPairingResponse,
  StartTransferRequest,
  WatchDeveloperSpaceResponse,
  WatchDisplayNameRequest,
  WatchDisplayNameResponse,
  WatchKeepLinkedCopiesResponse,
  WatchLockStateRequest,
  WatchLockStateResponse,
  WatchPairingStatusResponse,
  WatchResourcesListRequest,
  WatchResourcesListResponse,
  WatchSharedObjectHealthRequest,
  WatchSharedObjectHealthResponse,
  WatchSpaceStorageResponse,
  WatchStorageBackendsResponse,
  WatchStorageStatsRequest,
  WatchStorageStatsResponse,
  WatchSyncStatusRequest,
  WatchSyncStatusResponse,
  WatchSessionStateAtomsRequest,
  WatchSessionStateAtomsResponse,
  WatchTransferProgressResponse,
} from './session.pb.js'
import { SessionLockMode, SessionRef } from '../../core/session/session.pb.js'
import type { AccountOutcome } from '../../core/pairing/pairing.pb.js'
import type { SOInviteMessage } from '../../core/sobject/sobject.pb.js'
import type {
  PluginApproval,
  PluginApprovalState,
} from '../plugin/approval/approval.pb.js'
import type { Pricing } from '../../db/block/store/s3/s3.pb.js'
import { SharedObject, SharedObjectHealthError } from '../sobject/sobject.js'
import { SystemStatus } from '../status/status.js'
import type {
  PreviewSpaceLinkRequest,
  PreviewSpaceLinkResponse,
} from '../provider/spacewave/spacewave.pb.js'
import { SpacewaveSession } from './spacewave-session.js'
import { StateAtom } from '@aptre/bldr-sdk/state/state.js'

// Session is a session resource that provides access to session functionality.
//
// The MountSession directive will remain active until this resource is released.
export class Session extends Resource {
  // sessionRef is the provider identity retained for this mounted resource.
  public readonly sessionRef?: SessionRef

  // service is the session resource service.
  private service: SessionResourceService
  // _spacewave is the lazy-initialized SpacewaveSession wrapper.
  private _spacewave: SpacewaveSession | null = null
  // _systemStatus is the lazy-initialized SystemStatus wrapper.
  private _systemStatus: SystemStatus | null = null
  // streams shares the snapshot watches opened through this Session.
  private readonly streams = new SharedStreams()

  constructor(resourceRef: ClientResourceRef, sessionRef?: SessionRef) {
    super(resourceRef)
    this.sessionRef = SessionRef.clone(sessionRef) ?? undefined
    this.service = new SessionResourceServiceClient(resourceRef.client)
  }

  // spacewave returns the SpacewaveSession wrapper for session-scoped spacewave RPCs.
  // Both SessionResourceService and SpacewaveSessionResourceService are on the
  // same mux, so the same resourceRef works for both.
  public get spacewave(): SpacewaveSession {
    if (!this._spacewave) {
      this._spacewave = new SpacewaveSession(this.resourceRef)
    }
    return this._spacewave
  }

  // systemStatus returns the SystemStatus wrapper for system status Watch RPCs.
  // SystemStatusService is on the same session mux, so the same resourceRef works.
  public get systemStatus(): SystemStatus {
    if (!this._systemStatus) {
      this._systemStatus = new SystemStatus(this.resourceRef)
    }
    return this._systemStatus
  }

  // getSessionInfo returns information about this session.
  public async getSessionInfo(
    abortSignal?: AbortSignal,
  ): Promise<GetSessionInfoResponse> {
    return await this.service.GetSessionInfo({}, abortSignal)
  }

  // createSpace creates a new Space as a SharedObject within the Session.
  public async createSpace(
    req: CreateSpaceRequest,
    abortSignal?: AbortSignal,
  ): Promise<CreateSpaceResponse> {
    return await this.service.CreateSpace(req, abortSignal)
  }

  // ensureDeveloperSpace returns the account's developer Space, creating it
  // when the account has none.
  public async ensureDeveloperSpace(
    abortSignal?: AbortSignal,
  ): Promise<EnsureDeveloperSpaceResponse> {
    return await this.service.EnsureDeveloperSpace({}, abortSignal)
  }

  // watchDeveloperSpace streams the developer Space recorded in the account
  // settings, with an empty id while the account has none. It creates nothing.
  public watchDeveloperSpace(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchDeveloperSpaceResponse> {
    return this.service.WatchDeveloperSpace({}, abortSignal)
  }

  // watchResourcesList returns a stream of the full spaces list snapshots.
  // Watches of the same request share one stream.
  public watchResourcesList(
    req: WatchResourcesListRequest = {},
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchResourcesListResponse> {
    return this.streams.watch(
      'resources-list:' + WatchResourcesListRequest.toJsonString(req),
      (signal) => this.service.WatchResourcesList(req, signal),
      abortSignal,
    )
  }

  // watchSharedObjectHealth streams SharedObject health by SharedObject ID.
  public watchSharedObjectHealth(
    req: WatchSharedObjectHealthRequest,
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchSharedObjectHealthResponse> {
    return this.service.WatchSharedObjectHealth(req, abortSignal)
  }

  // watchSyncStatus streams session sync status snapshots.
  public watchSyncStatus(
    req?: WatchSyncStatusRequest,
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchSyncStatusResponse> {
    return this.service.WatchSyncStatus(req ?? {}, abortSignal)
  }

  // watchStorageStats streams session storage usage snapshots.
  public watchStorageStats(
    req?: WatchStorageStatsRequest,
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchStorageStatsResponse> {
    return this.service.WatchStorageStats(req ?? {}, abortSignal)
  }

  // watchStorageBackends streams the account's storage backends and the
  // Spaces placed on each.
  public watchStorageBackends(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchStorageBackendsResponse> {
    return this.service.WatchStorageBackends({}, abortSignal)
  }

  // checkStorageBackend runs the connectivity check against a saved backend,
  // or against an unsaved location and credentials.
  public async checkStorageBackend(
    req: CheckStorageBackendRequest,
    abortSignal?: AbortSignal,
  ): Promise<CheckStorageBackendResponse> {
    return await this.service.CheckStorageBackend(req, abortSignal)
  }

  // addStorageBackend checks a bucket and saves it when the check passes.
  // The response carries no id when the check failed and nothing was saved.
  public async addStorageBackend(
    req: AddStorageBackendRequest,
    abortSignal?: AbortSignal,
  ): Promise<AddStorageBackendResponse> {
    return await this.service.AddStorageBackend(req, abortSignal)
  }

  // removeStorageBackend removes a storage backend that holds no Space.
  public async removeStorageBackend(
    storageBackendId: string,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.RemoveStorageBackend({ storageBackendId }, abortSignal)
  }

  // setDefaultStorageBackend selects the backend new Spaces use. An empty id
  // returns new Spaces to the account's own storage.
  public async setDefaultStorageBackend(
    storageBackendId: string,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.SetDefaultStorageBackend(
      { storageBackendId },
      abortSignal,
    )
  }

  // setStorageBackendPricing overrides the price list storage reclaim uses
  // for a backend. No pricing returns the backend to the published prices of
  // the endpoint's service.
  public async setStorageBackendPricing(
    storageBackendId: string,
    pricing?: Pricing,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.SetStorageBackendPricing(
      { storageBackendId, pricing },
      abortSignal,
    )
  }

  // watchSpaceStorage streams where a Space's blocks are stored and the
  // progress of their upload.
  public watchSpaceStorage(
    sharedObjectId: string,
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchSpaceStorageResponse> {
    return this.service.WatchSpaceStorage({ sharedObjectId }, abortSignal)
  }

  // moveSpaceStorage moves a Space's blocks to a storage backend, or to the
  // account's own storage when storageBackendId is empty, and streams the
  // progress. Uploading continues if the caller stops early.
  public moveSpaceStorage(
    sharedObjectId: string,
    storageBackendId: string,
    abortSignal?: AbortSignal,
  ): AsyncIterable<MoveSpaceStorageResponse> {
    return this.service.MoveSpaceStorage(
      { sharedObjectId, storageBackendId },
      abortSignal,
    )
  }

  // mountSharedObject mounts a shared object and returns the SharedObject resource.
  public async mountSharedObject(
    req: MountSharedObjectRequest,
    abortSignal?: AbortSignal,
  ): Promise<SharedObject> {
    const resp = await this.service.MountSharedObject(req, abortSignal)
    if (resp.health) throw new SharedObjectHealthError(resp.health)
    const { resourceId, ...meta } = resp
    return this.resourceRef.createResource(resourceId ?? 0, SharedObject, meta)
  }

  // watchLockState streams the current lock state and updates on changes.
  public watchLockState(
    req?: WatchLockStateRequest,
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchLockStateResponse> {
    return this.service.WatchLockState(req ?? {}, abortSignal)
  }

  // unlockSession unlocks a PIN-locked session with the given PIN.
  public async unlockSession(
    pin: Uint8Array,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.UnlockSession({ pin }, abortSignal)
  }

  // setLockMode changes the session lock mode.
  public async setLockMode(
    mode: SessionLockMode,
    pin?: Uint8Array,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.SetLockMode({ mode, pin }, abortSignal)
  }

  // setDirectP2PEnabled updates the durable Session-local direct transport policy.
  public async setDirectP2PEnabled(
    enabled: boolean,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.SetDirectP2PEnabled({ enabled }, abortSignal)
  }

  // setBackgroundPlugin confirms or withdraws running a plugin of a Space in
  // the background while this Session runs. A suspended confirmation stays
  // saved while the plugin does not run in the background.
  public async setBackgroundPlugin(
    spaceId: string,
    pluginId: string,
    enabled: boolean,
    suspended: boolean,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.SetBackgroundPlugin(
      { spaceId, pluginId, enabled, suspended },
      abortSignal,
    )
  }

  // setPluginApproval records this device's decision about one plugin build,
  // named by the hash of its manifest root.
  public async setPluginApproval(
    pluginId: string,
    manifestRoot: string,
    state: PluginApprovalState,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.SetPluginApproval(
      { pluginId, manifestRoot, state },
      abortSignal,
    )
  }

  // watchPluginApprovals yields every plugin decision on this device, by
  // plugin ID and manifest root, and yields them all again after each change.
  public async *watchPluginApprovals(
    abortSignal?: AbortSignal,
  ): AsyncIterable<ReadonlyMap<string, ReadonlyMap<string, PluginApproval>>> {
    let decisions = new Map<string, Map<string, PluginApproval>>()
    for await (const resp of this.service.WatchPluginApprovals(
      {},
      abortSignal,
    )) {
      // The first message replaces what came before. Later ones add to it.
      decisions = new Map(resp.snapshot ? [] : decisions)
      for (const approval of resp.approvals ?? []) {
        const pluginId = approval.pluginId ?? ''
        const builds = new Map(decisions.get(pluginId))
        builds.set(approval.manifestRoot ?? '', approval)
        decisions.set(pluginId, builds)
      }
      yield decisions
    }
  }

  // lockSession locks a running session, scrubbing the privkey and
  // requiring PIN re-entry. Only works when PIN mode is configured.
  public async lockSession(abortSignal?: AbortSignal): Promise<void> {
    await this.service.LockSession({}, abortSignal)
  }

  // generatePairingCode creates a pairing code for P2P device linking.
  public async generatePairingCode(abortSignal?: AbortSignal): Promise<string> {
    const resp = await this.service.GeneratePairingCode({}, abortSignal)
    return resp.code ?? ''
  }

  // completePairing links this session to the peer that registered a pairing
  // code and returns that peer ID. Set remotePeerId when the page already
  // resolved the code, since the relay resolves each code only once.
  public async completePairing(
    request: CompletePairingRequest,
    abortSignal?: AbortSignal,
  ): Promise<string> {
    const resp = await this.service.CompletePairing(request, abortSignal)
    return resp.remotePeerId ?? ''
  }

  // selectPairingAccount fixes the proposed account relationship before approval.
  public async selectPairingAccount(
    outcome: AccountOutcome,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.SelectPairingAccount({ outcome }, abortSignal)
  }

  // getSASEmoji derives the SAS emoji verification sequence for a remote peer.
  public async getSASEmoji(
    remotePeerId: string,
    abortSignal?: AbortSignal,
  ): Promise<string[]> {
    const resp = await this.service.GetSASEmoji({ remotePeerId }, abortSignal)
    return resp.emoji ?? []
  }

  // confirmSASMatch sends the user's SAS emoji verification decision to the
  // bilateral confirmation exchange running over the bifrost link.
  public async confirmSASMatch(
    confirmed: boolean,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.ConfirmSASMatch({ confirmed }, abortSignal)
  }

  // confirmPairing returns the durable account attachment from the approved exchange.
  public async confirmPairing(
    remotePeerId: string,
    displayName?: string,
    abortSignal?: AbortSignal,
  ): Promise<ConfirmPairingResponse> {
    return await this.service.ConfirmPairing(
      { remotePeerId, displayName: displayName ?? '' },
      abortSignal,
    )
  }

  // deleteSpace deletes a space and its associated storage.
  public async deleteSpace(
    sharedObjectId: string,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.DeleteSpace({ sharedObjectId }, abortSignal)
  }

  // renameSpace updates the display name metadata for a space.
  public async renameSpace(
    request: RenameSpaceRequest,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.RenameSpace(request, abortSignal)
  }

  // deleteAccount deletes the account associated with this session.
  // deleteAccount cleans ObjectStore keys, removes GC edges, runs volume GC,
  // and removes the session from the list.
  public async deleteAccount(
    sessionIdx: number,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.DeleteAccount({ sessionIdx }, abortSignal)
  }

  // accessStateAtom accesses a session-scoped state atom resource.
  // State is persisted in the session's provider account volume.
  public async accessStateAtom(
    request?: AccessSessionStateAtomRequest,
    abortSignal?: AbortSignal,
  ): Promise<StateAtom> {
    const resp = await this.service.AccessStateAtom(request ?? {}, abortSignal)
    return this.resourceRef.createResource(resp.resourceId ?? 0, StateAtom)
  }

  // watchStateAtoms streams the known session state atom store ids on change.
  public watchStateAtoms(
    request?: WatchSessionStateAtomsRequest,
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchSessionStateAtomsResponse> {
    return this.service.WatchStateAtoms(request ?? {}, abortSignal)
  }

  // getTransferInventory returns the list of spaces on a session for transfer planning.
  public async getTransferInventory(
    sessionIndex: number,
    abortSignal?: AbortSignal,
  ): Promise<GetTransferInventoryResponse> {
    return await this.service.GetTransferInventory(
      { sessionIndex },
      abortSignal,
    )
  }

  // startTransfer starts a transfer operation between two sessions.
  public async startTransfer(
    req: StartTransferRequest,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.StartTransfer(req, abortSignal)
  }

  // watchTransferProgress streams transfer state updates for an active transfer.
  public watchTransferProgress(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchTransferProgressResponse> {
    return this.service.WatchTransferProgress({}, abortSignal)
  }

  // cancelTransfer stops an in-progress transfer.
  public async cancelTransfer(abortSignal?: AbortSignal): Promise<void> {
    await this.service.CancelTransfer({}, abortSignal)
  }

  // getTransferStatus returns whether a transfer is active or a checkpoint exists.
  public async getTransferStatus(
    abortSignal?: AbortSignal,
  ): Promise<GetTransferStatusResponse> {
    return await this.service.GetTransferStatus({}, abortSignal)
  }

  // watchPairingStatus streams pairing state changes during device linking.
  public watchPairingStatus(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchPairingStatusResponse> {
    return this.service.WatchPairingStatus({}, abortSignal)
  }

  // createSpaceInvite creates an invite for a space shared object.
  // createSpaceInvite returns the full response including the invite message
  // and optional short code.
  public async createSpaceInvite(
    request: CreateSpaceInviteRequest,
    abortSignal?: AbortSignal,
  ): Promise<CreateSpaceInviteResponse> {
    return await this.service.CreateSpaceInvite(request, abortSignal)
  }

  // listSpaceInvites lists invites on a space shared object.
  public async listSpaceInvites(
    spaceId: string,
    abortSignal?: AbortSignal,
  ): Promise<ListSpaceInvitesResponse> {
    return await this.service.ListSpaceInvites({ spaceId }, abortSignal)
  }

  // listSpaceParticipants lists participants on a space shared object.
  public async listSpaceParticipants(
    spaceId: string,
    abortSignal?: AbortSignal,
  ): Promise<ListSpaceParticipantsResponse> {
    return await this.service.ListSpaceParticipants({ spaceId }, abortSignal)
  }

  // removeSpaceParticipants removes participants in one configuration change.
  public async removeSpaceParticipants(
    spaceId: string,
    peerIds: string[],
    abortSignal?: AbortSignal,
  ): Promise<RemoveSpaceParticipantsResponse> {
    return await this.service.RemoveSpaceParticipants(
      { spaceId, peerIds },
      abortSignal,
    )
  }

  // revokeSpaceInvite revokes an invite on a space shared object.
  public async revokeSpaceInvite(
    spaceId: string,
    inviteId: string,
    abortSignal?: AbortSignal,
  ): Promise<RevokeSpaceInviteResponse> {
    return await this.service.RevokeSpaceInvite(
      { spaceId, inviteId },
      abortSignal,
    )
  }

  // resolveSpaceJoinRequest grants or refuses the pending join request of
  // peerId. A grant admits the peer, which receives its grant when it redeems
  // the invite again.
  public async resolveSpaceJoinRequest(
    spaceId: string,
    peerId: string,
    grant: boolean,
    abortSignal?: AbortSignal,
  ): Promise<ResolveSpaceJoinRequestResponse> {
    return await this.service.ResolveSpaceJoinRequest(
      { spaceId, peerId, grant },
      abortSignal,
    )
  }

  // withdrawSpaceJoinRequest withdraws this session's pending request to join
  // through inviteMessage. Withdrawing a request that no longer waits succeeds.
  public async withdrawSpaceJoinRequest(
    inviteMessage: SOInviteMessage,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.WithdrawSpaceJoinRequest({ inviteMessage }, abortSignal)
  }

  // leaveSpace relinquishes the session account's grants on a space. When the
  // account owns the space and others remain, successorPeerId selects the new
  // owner. An empty successorPeerId selects an owner.
  public async leaveSpace(
    sharedObjectId: string,
    successorPeerId = '',
    abortSignal?: AbortSignal,
  ): Promise<LeaveSpaceResponse> {
    return await this.service.LeaveSpace(
      { sharedObjectId, successorPeerId },
      abortSignal,
    )
  }

  // joinSpaceViaInvite joins a space using an out-of-band invite message.
  // ownerUdpAddr is the host:port where a local account reaches the owner
  // over UDP, or empty to reach it through signaling.
  public async joinSpaceViaInvite(
    inviteMessage: SOInviteMessage,
    targetedInvitationEnvelope?: Uint8Array,
    ownerUdpAddr = '',
    abortSignal?: AbortSignal,
  ): Promise<JoinSpaceViaInviteResponse> {
    return await this.service.JoinSpaceViaInvite(
      { inviteMessage, targetedInvitationEnvelope, ownerUdpAddr },
      abortSignal,
    )
  }

  // createLocalPairingOffer generates a WebRTC SDP offer for no-cloud pairing.
  public async createLocalPairingOffer(
    abortSignal?: AbortSignal,
  ): Promise<CreateLocalPairingOfferResponse> {
    return await this.service.CreateLocalPairingOffer({}, abortSignal)
  }

  // acceptLocalPairingOffer accepts a remote offer and returns an answer.
  public async acceptLocalPairingOffer(
    offerPayload: string,
    offerCurrentAccount = false,
    abortSignal?: AbortSignal,
  ): Promise<AcceptLocalPairingOfferResponse> {
    return await this.service.AcceptLocalPairingOffer(
      { offerPayload, offerCurrentAccount },
      abortSignal,
    )
  }

  // acceptLocalPairingAnswer accepts a remote answer to complete the connection.
  public async acceptLocalPairingAnswer(
    answerPayload: string,
    abortSignal?: AbortSignal,
  ): Promise<AcceptLocalPairingAnswerResponse> {
    return await this.service.AcceptLocalPairingAnswer(
      { answerPayload },
      abortSignal,
    )
  }

  // startNearbyPairing starts an explicit user-gated Wi-Fi Aware pairing beacon.
  public async startNearbyPairing(
    request: Partial<StartNearbyPairingRequest> = {},
    abortSignal?: AbortSignal,
  ): Promise<StartNearbyPairingResponse> {
    return await this.service.StartNearbyPairing(request, abortSignal)
  }

  // cancelNearbyPairing stops any active nearby pairing beacon or exchange.
  public async cancelNearbyPairing(abortSignal?: AbortSignal): Promise<void> {
    await this.service.CancelNearbyPairing({}, abortSignal)
  }

  // setDisplayName updates the account's friendly display name in AccountSettings.
  public async setDisplayName(
    displayName: string,
    abortSignal?: AbortSignal,
  ): Promise<SetDisplayNameResponse> {
    return await this.service.SetDisplayName({ displayName }, abortSignal)
  }

  // watchDisplayName streams the account's friendly display name from AccountSettings.
  public watchDisplayName(
    request: WatchDisplayNameRequest = {},
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchDisplayNameResponse> {
    return this.service.WatchDisplayName(request, abortSignal)
  }

  // setKeepLinkedCopies stores whether this Device keeps a full copy of the
  // account's Spaces, including the chunks a linked file on another Device
  // holds. Resolves once the setting is stored.
  public async setKeepLinkedCopies(
    keep: boolean,
    abortSignal?: AbortSignal,
  ): Promise<SetKeepLinkedCopiesResponse> {
    return await this.service.SetKeepLinkedCopies({ keep }, abortSignal)
  }

  // watchKeepLinkedCopies streams this Device's keep-full-copy setting, then
  // each change any session of the account makes. Watches share one stream.
  public watchKeepLinkedCopies(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchKeepLinkedCopiesResponse> {
    return this.streams.watch(
      'keep-linked-copies',
      (signal) => this.service.WatchKeepLinkedCopies({}, signal),
      abortSignal,
    )
  }

  // previewSpaceLink verifies a signed SpaceLink ticket without consuming its nonce.
  public async previewSpaceLink(
    request: PreviewSpaceLinkRequest,
    abortSignal?: AbortSignal,
  ): Promise<PreviewSpaceLinkResponse> {
    return await this.service.PreviewSpaceLink(request, abortSignal)
  }

  // approveSpaceLink approves a signed SpaceLink Device ticket for a target Space.
  public async approveSpaceLink(
    request: ApproveSpaceLinkRequest,
    abortSignal?: AbortSignal,
  ): Promise<ApproveSpaceLinkResponse> {
    return await this.service.ApproveSpaceLink(request, abortSignal)
  }

  // retireDevice removes a Device from a Space and marks its record retired.
  public async retireDevice(
    request: RetireDeviceRequest,
    abortSignal?: AbortSignal,
  ): Promise<RetireDeviceResponse> {
    return await this.service.RetireDevice(request, abortSignal)
  }
}
