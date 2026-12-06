import { ClientResourceRef } from '@aptre/bldr-sdk/resource/client.js'
import { Resource } from '@aptre/bldr-sdk/resource/resource.js'
import type {
  AddLocalEntityKeypairRequest,
  AddLocalEntityKeypairResponse,
  ApproveLocalSpaceLinkRequest,
  ApproveLocalSpaceLinkResponse,
  RemoveLocalEntityKeypairRequest,
  RemoveLocalEntityKeypairResponse,
  SetLocalDisplayNameRequest,
  SetLocalDisplayNameResponse,
  WatchLocalDisplayNameRequest,
  WatchLocalDisplayNameResponse,
} from './local-session.pb.js'
import type {
  PreviewSpaceLinkRequest,
  PreviewSpaceLinkResponse,
} from '../provider/spacewave/spacewave.pb.js'
import {
  LocalSessionResourceService,
  LocalSessionResourceServiceClient,
} from './local-session_srpc.pb.js'

// LocalSession wraps the LocalSessionResourceService SRPC client.
// Access via session.localProvider on a local session.
export class LocalSession extends Resource {
  private service: LocalSessionResourceService

  constructor(resourceRef: ClientResourceRef) {
    super(resourceRef)
    this.service = new LocalSessionResourceServiceClient(resourceRef.client)
  }

  // addEntityKeypair derives an entity key from a credential and adds it to AccountSettings.
  public async addEntityKeypair(
    request: AddLocalEntityKeypairRequest,
    abortSignal?: AbortSignal,
  ): Promise<AddLocalEntityKeypairResponse> {
    return await this.service.AddEntityKeypair(request, abortSignal)
  }

  // removeEntityKeypair removes an entity keypair from AccountSettings.
  public async removeEntityKeypair(
    request: RemoveLocalEntityKeypairRequest,
    abortSignal?: AbortSignal,
  ): Promise<RemoveLocalEntityKeypairResponse> {
    return await this.service.RemoveEntityKeypair(request, abortSignal)
  }

  // setDisplayName updates the local provider account display name.
  public async setDisplayName(
    request: SetLocalDisplayNameRequest,
    abortSignal?: AbortSignal,
  ): Promise<SetLocalDisplayNameResponse> {
    return await this.service.SetDisplayName(request, abortSignal)
  }

  // watchDisplayName streams the local provider account display name.
  public watchDisplayName(
    request?: WatchLocalDisplayNameRequest,
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchLocalDisplayNameResponse> {
    return this.service.WatchDisplayName(request ?? {}, abortSignal)
  }

  // previewSpaceLink verifies a SpaceLink ticket on a local session without consuming its nonce.
  public async previewSpaceLink(
    request: PreviewSpaceLinkRequest,
    abortSignal?: AbortSignal,
  ): Promise<PreviewSpaceLinkResponse> {
    return await this.service.PreviewSpaceLink(request, abortSignal)
  }

  // approveSpaceLink approves a SpaceLink Device ticket for a local Space.
  public async approveSpaceLink(
    request: ApproveLocalSpaceLinkRequest,
    abortSignal?: AbortSignal,
  ): Promise<ApproveLocalSpaceLinkResponse> {
    return await this.service.ApproveSpaceLink(request, abortSignal)
  }
}
