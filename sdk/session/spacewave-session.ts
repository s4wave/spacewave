import { ClientResourceRef } from '@aptre/bldr-sdk/resource/client.js'
import { Resource } from '@aptre/bldr-sdk/resource/resource.js'
import { SpacewaveSessionResourceServiceClient } from './spacewave-session_srpc.pb.js'
import { SharedObjectSelfEnrollment } from './shared-object-self-enrollment.js'
import type {
  MountSharedObjectSelfEnrollmentResponse,
  StartGlobeSessionResponse,
} from './spacewave-session.pb.js'
import type {
  AcceptOrganizationTargetedInvitationResponse,
  AcceptSpaceTargetedInvitationResponse,
  AddEmailResponse,
  CancelCheckoutSessionResponse,
  CancelSubscriptionResponse,
  ConfirmDeleteNowCodeResponse,
  CreateBillingPortalResponse,
  CreateCheckoutSessionRequest,
  CreateCheckoutSessionResponse,
  CreateLinkedLocalSessionResponse,
  CreateOrgInviteRequest,
  CreateOrgInviteResponse,
  CreateOrganizationResponse,
  CreateOrganizationTargetedInvitationByUsernameResponse,
  CreateTargetedInvitationRequest,
  CreateTargetedInvitationResponse,
  CreateSpaceTargetedInvitationByUsernameResponse,
  DeleteOrganizationResponse,
  EnrollForHandoffRequest,
  EnrollForHandoffResponse,
  EnrollSpaceMemberResponse,
  RemoveSpaceMemberResponse,
  RefreshBillingStateResponse,
  GetLinkedLocalSessionResponse,
  GetTargetedInvitationResponse,
  ListTargetedInvitationsResponse,
  LookupInviteCodeResponse,
  JoinOrganizationResponse,
  LeaveOrganizationResponse,
  ProcessTargetedInvitationResponse,
  ProcessMailboxEntryResponse,
  PreviewSpaceLinkRequest,
  PreviewSpaceLinkResponse,
  RequestDeleteNowEmailResponse,
  WatchOrganizationsResponse,
  ReactivateSubscriptionResponse,
  RepairSharedObjectResponse,
  RetrySharedObjectConfigChangeResponse,
  RemoveEmailResponse,
  SetPrimaryEmailResponse,
  ReinitializeSharedObjectResponse,
  RemoveOrgMemberResponse,
  ResetSessionRequest,
  ResolveUsernameRequest,
  ResolveUsernameResponse,
  RevokeTargetedInvitationResponse,
  RevokeOrgInviteResponse,
  SendVerificationEmailResponse,
  SetBillingSpendingLimitResponse,
  BillingConsent,
  TransferResourceResponse,
  AssignBillingAccountResponse,
  DetachBillingAccountResponse,
  ListManagedBillingAccountsResponse,
  RedeemInviteResponse,
  StartDesktopSSOLinkRequest,
  StartDesktopPasskeyReauthRequest,
  StartDesktopPasskeyReauthResponse,
  StartDesktopSSOLinkResponse,
  ApproveSpaceLinkRequest,
  ApproveSpaceLinkResponse,
  UnlinkLocalSessionResponse,
  UpdateOrganizationResponse,
  UndoDeleteNowResponse,
  VerifyEmailCodeResponse,
  WatchCheckoutStatusResponse,
  WatchEmailsResponse,
  WatchBillingStateResponse,
  WatchOrganizationStateResponse,
  WatchOnboardingStatusResponse,
  WatchSubscriptionStatusResponse,
} from '../provider/spacewave/spacewave.pb.js'
import type { SOParticipantRole } from '../../core/sobject/sobject.pb.js'

// SpacewaveSession wraps the SpacewaveSessionResourceService SRPC client.
// Access via session.spacewave on a spacewave session. All RPCs are post-auth
// and session-scoped: they resolve the spacewave provider account directly
// from the session without scanning.
export class SpacewaveSession extends Resource {
  private service: SpacewaveSessionResourceServiceClient

  constructor(resourceRef: ClientResourceRef) {
    super(resourceRef)
    this.service = new SpacewaveSessionResourceServiceClient(resourceRef.client)
  }

  // watchOnboardingStatus streams Onboarding Status, the session route-status
  // projection used by cloud routing screens. Wire names stay historical.
  public watchOnboardingStatus(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchOnboardingStatusResponse> {
    return this.service.WatchOnboardingStatus({}, abortSignal)
  }

  // createLinkedLocalSession creates a local provider session with cloud identity.
  public async createLinkedLocalSession(
    abortSignal?: AbortSignal,
  ): Promise<CreateLinkedLocalSessionResponse> {
    return await this.service.CreateLinkedLocalSession({}, abortSignal)
  }

  // getLinkedLocalSession returns the linked local session index if it exists.
  public async getLinkedLocalSession(
    abortSignal?: AbortSignal,
  ): Promise<GetLinkedLocalSessionResponse> {
    return await this.service.GetLinkedLocalSession({}, abortSignal)
  }

  // unlinkLocalSession unlinks the linked local session.
  public async unlinkLocalSession(
    abortSignal?: AbortSignal,
  ): Promise<UnlinkLocalSessionResponse> {
    return await this.service.UnlinkLocalSession({}, abortSignal)
  }

  // createCheckoutSession creates a Stripe Checkout Session for subscription.
  public async createCheckoutSession(
    request: CreateCheckoutSessionRequest,
    abortSignal?: AbortSignal,
  ): Promise<CreateCheckoutSessionResponse> {
    return await this.service.CreateCheckoutSession(request, abortSignal)
  }

  // cancelCheckoutSession cancels pending checkout and expires the Stripe session.
  public async cancelCheckoutSession(
    abortSignal?: AbortSignal,
  ): Promise<CancelCheckoutSessionResponse> {
    return await this.service.CancelCheckoutSession({}, abortSignal)
  }

  // watchSubscriptionStatus streams billing account state changes.
  public watchSubscriptionStatus(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchSubscriptionStatusResponse> {
    return this.service.WatchSubscriptionStatus({}, abortSignal)
  }

  // watchBillingState streams combined billing account state and usage.
  public watchBillingState(
    billingAccountId?: string,
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchBillingStateResponse> {
    return this.service.WatchBillingState({ billingAccountId }, abortSignal)
  }

  // watchCheckoutStatus streams checkout attempt status changes.
  public watchCheckoutStatus(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchCheckoutStatusResponse> {
    return this.service.WatchCheckoutStatus({}, abortSignal)
  }

  // enrollForHandoff registers the receiving client's independent Session key.
  public async enrollForHandoff(
    request: EnrollForHandoffRequest,
    abortSignal?: AbortSignal,
  ): Promise<EnrollForHandoffResponse> {
    return await this.service.EnrollForHandoff(request, abortSignal)
  }

  // previewSpaceLink verifies a SpaceLink ticket for trusted UI display.
  public async previewSpaceLink(
    request: PreviewSpaceLinkRequest,
    abortSignal?: AbortSignal,
  ): Promise<PreviewSpaceLinkResponse> {
    return await this.service.PreviewSpaceLink(request, abortSignal)
  }

  // approveSpaceLink approves a SpaceLink ticket for a target Space.
  public async approveSpaceLink(
    request: ApproveSpaceLinkRequest,
    abortSignal?: AbortSignal,
  ): Promise<ApproveSpaceLinkResponse> {
    return await this.service.ApproveSpaceLink(request, abortSignal)
  }

  // refreshBillingState invalidates the cached billing snapshot so watches reload.
  public async refreshBillingState(
    billingAccountId?: string,
    abortSignal?: AbortSignal,
  ): Promise<RefreshBillingStateResponse> {
    return await this.service.RefreshBillingState(
      { billingAccountId },
      abortSignal,
    )
  }

  // cancelSubscription cancels the active subscription.
  public async cancelSubscription(
    billingAccountId?: string,
    abortSignal?: AbortSignal,
  ): Promise<CancelSubscriptionResponse> {
    return await this.service.CancelSubscription(
      { billingAccountId },
      abortSignal,
    )
  }

  // reactivateSubscription reactivates a canceled subscription.
  public async reactivateSubscription(
    billingAccountId?: string,
    abortSignal?: AbortSignal,
  ): Promise<ReactivateSubscriptionResponse> {
    return await this.service.ReactivateSubscription(
      { billingAccountId },
      abortSignal,
    )
  }

  // setBillingSpendingLimit persists an explicitly selected recurring budget.
  public async setBillingSpendingLimit(
    consent: BillingConsent,
    billingAccountId?: string,
    abortSignal?: AbortSignal,
  ): Promise<SetBillingSpendingLimitResponse> {
    return await this.service.SetBillingSpendingLimit(
      { consent, billingAccountId },
      abortSignal,
    )
  }

  // createBillingPortal creates a Stripe billing portal session URL.
  public async createBillingPortal(
    billingAccountId?: string,
    abortSignal?: AbortSignal,
  ): Promise<CreateBillingPortalResponse> {
    return await this.service.CreateBillingPortal(
      { billingAccountId },
      abortSignal,
    )
  }

  // requestDeleteNowEmail sends a delete-now confirmation email with a code and link.
  public async requestDeleteNowEmail(
    abortSignal?: AbortSignal,
  ): Promise<RequestDeleteNowEmailResponse> {
    return await this.service.RequestDeleteNowEmail({}, abortSignal)
  }

  // confirmDeleteNowCode finalizes delete-now using the 6-digit code from email.
  public async confirmDeleteNowCode(
    code: string,
    abortSignal?: AbortSignal,
  ): Promise<ConfirmDeleteNowCodeResponse> {
    return await this.service.ConfirmDeleteNowCode({ code }, abortSignal)
  }

  // undoDeleteNow cancels a pending delete-now countdown.
  public async undoDeleteNow(
    abortSignal?: AbortSignal,
  ): Promise<UndoDeleteNowResponse> {
    return await this.service.UndoDeleteNow({}, abortSignal)
  }

  // watchOrganizations streams the user's org list, emitting on membership changes.
  public watchOrganizations(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchOrganizationsResponse> {
    return this.service.WatchOrganizations({}, abortSignal)
  }

  // createOrganization creates a new organization.
  public async createOrganization(
    displayName: string,
    abortSignal?: AbortSignal,
  ): Promise<CreateOrganizationResponse> {
    return await this.service.CreateOrganization({ displayName }, abortSignal)
  }

  // watchOrganizationState streams one organization's combined mutable state.
  public watchOrganizationState(
    orgId: string,
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchOrganizationStateResponse> {
    return this.service.WatchOrganizationState({ orgId }, abortSignal)
  }

  // updateOrganization updates an organization's display name.
  public async updateOrganization(
    orgId: string,
    displayName: string,
    abortSignal?: AbortSignal,
  ): Promise<UpdateOrganizationResponse> {
    return await this.service.UpdateOrganization(
      { orgId, displayName },
      abortSignal,
    )
  }

  // deleteOrganization deletes an organization.
  public async deleteOrganization(
    orgId: string,
    abortSignal?: AbortSignal,
  ): Promise<DeleteOrganizationResponse> {
    return await this.service.DeleteOrganization({ orgId }, abortSignal)
  }

  // revokeOrgInvite revokes an invite by ID.
  public async revokeOrgInvite(
    orgId: string,
    inviteId: string,
    abortSignal?: AbortSignal,
  ): Promise<RevokeOrgInviteResponse> {
    return await this.service.RevokeOrgInvite({ orgId, inviteId }, abortSignal)
  }

  // leaveOrganization leaves an organization.
  public async leaveOrganization(
    orgId: string,
    abortSignal?: AbortSignal,
  ): Promise<LeaveOrganizationResponse> {
    return await this.service.LeaveOrganization({ orgId }, abortSignal)
  }

  // repairSharedObject retries owner-side recovery for a broken shared object.
  public async repairSharedObject(
    sharedObjectId: string,
    abortSignal?: AbortSignal,
  ): Promise<RepairSharedObjectResponse> {
    return await this.service.RepairSharedObject(
      { sharedObjectId },
      abortSignal,
    )
  }

  // retrySharedObjectConfigChange runs the shared object's undecided
  // configuration change again at once.
  public async retrySharedObjectConfigChange(
    sharedObjectId: string,
    abortSignal?: AbortSignal,
  ): Promise<RetrySharedObjectConfigChangeResponse> {
    return await this.service.RetrySharedObjectConfigChange(
      { sharedObjectId },
      abortSignal,
    )
  }

  // reinitializeSharedObject destructively rewrites a broken shared object in place.
  public async reinitializeSharedObject(
    sharedObjectId: string,
    abortSignal?: AbortSignal,
  ): Promise<ReinitializeSharedObjectResponse> {
    return await this.service.ReinitializeSharedObject(
      { sharedObjectId },
      abortSignal,
    )
  }

  // mountSharedObjectSelfEnrollment mounts the post-sign-in self-enrollment resource.
  public async mountSharedObjectSelfEnrollment(
    abortSignal?: AbortSignal,
  ): Promise<SharedObjectSelfEnrollment> {
    const resp: MountSharedObjectSelfEnrollmentResponse =
      await this.service.MountSharedObjectSelfEnrollment({}, abortSignal)
    return this.resourceRef.createResource(
      resp.resourceId ?? 0,
      SharedObjectSelfEnrollment,
    )
  }

  // removeOrgMember removes a member from an organization.
  public async removeOrgMember(
    orgId: string,
    memberId: string,
    abortSignal?: AbortSignal,
  ): Promise<RemoveOrgMemberResponse> {
    return await this.service.RemoveOrgMember({ orgId, memberId }, abortSignal)
  }

  // createOrgInvite creates an invite for an organization.
  public async createOrgInvite(
    request: CreateOrgInviteRequest,
    abortSignal?: AbortSignal,
  ): Promise<CreateOrgInviteResponse> {
    return await this.service.CreateOrgInvite(request, abortSignal)
  }

  // resolveUsername resolves an exact username for an allowed invite context.
  public async resolveUsername(
    request: ResolveUsernameRequest,
    abortSignal?: AbortSignal,
  ): Promise<ResolveUsernameResponse> {
    return await this.service.ResolveUsername(request, abortSignal)
  }

  // createTargetedInvitation creates a signed pending targeted invitation.
  public async createTargetedInvitation(
    request: CreateTargetedInvitationRequest,
    abortSignal?: AbortSignal,
  ): Promise<CreateTargetedInvitationResponse> {
    return await this.service.CreateTargetedInvitation(request, abortSignal)
  }

  // createSpaceTargetedInvitationByUsername creates a Space invite by username.
  public async createSpaceTargetedInvitationByUsername(
    username: string,
    spaceId: string,
    role: string,
    abortSignal?: AbortSignal,
  ): Promise<CreateSpaceTargetedInvitationByUsernameResponse> {
    return await this.service.CreateSpaceTargetedInvitationByUsername(
      { username, spaceId, role },
      abortSignal,
    )
  }

  // acceptSpaceTargetedInvitation accepts a Space targeted invitation.
  public async acceptSpaceTargetedInvitation(
    id: string,
    abortSignal?: AbortSignal,
  ): Promise<AcceptSpaceTargetedInvitationResponse> {
    return await this.service.AcceptSpaceTargetedInvitation({ id }, abortSignal)
  }

  // createOrganizationTargetedInvitationByUsername creates an org invite by username.
  public async createOrganizationTargetedInvitationByUsername(
    username: string,
    orgId: string,
    role: string,
    abortSignal?: AbortSignal,
  ): Promise<CreateOrganizationTargetedInvitationByUsernameResponse> {
    return await this.service.CreateOrganizationTargetedInvitationByUsername(
      { username, orgId, role },
      abortSignal,
    )
  }

  // acceptOrganizationTargetedInvitation accepts an org targeted invitation.
  public async acceptOrganizationTargetedInvitation(
    id: string,
    abortSignal?: AbortSignal,
  ): Promise<AcceptOrganizationTargetedInvitationResponse> {
    return await this.service.AcceptOrganizationTargetedInvitation(
      { id },
      abortSignal,
    )
  }

  // listTargetedInvitations lists the caller's targeted invitation inbox.
  public async listTargetedInvitations(
    abortSignal?: AbortSignal,
  ): Promise<ListTargetedInvitationsResponse> {
    return await this.service.ListTargetedInvitations({}, abortSignal)
  }

  // watchTargetedInvitations streams the caller's targeted invitation inbox.
  public watchTargetedInvitations(
    abortSignal?: AbortSignal,
  ): AsyncIterable<ListTargetedInvitationsResponse> {
    return this.service.WatchTargetedInvitations({}, abortSignal)
  }

  // getTargetedInvitation reads one targeted invitation.
  public async getTargetedInvitation(
    id: string,
    abortSignal?: AbortSignal,
  ): Promise<GetTargetedInvitationResponse> {
    return await this.service.GetTargetedInvitation({ id }, abortSignal)
  }

  // revokeTargetedInvitation revokes one pending targeted invitation.
  public async revokeTargetedInvitation(
    id: string,
    abortSignal?: AbortSignal,
  ): Promise<RevokeTargetedInvitationResponse> {
    return await this.service.RevokeTargetedInvitation({ id }, abortSignal)
  }

  // processTargetedInvitation applies a recipient lifecycle action.
  public async processTargetedInvitation(
    id: string,
    action: string,
    abortSignal?: AbortSignal,
  ): Promise<ProcessTargetedInvitationResponse> {
    return await this.service.ProcessTargetedInvitation(
      { id, action },
      abortSignal,
    )
  }

  // joinOrganization joins an organization via invite token.
  public async joinOrganization(
    token: string,
    abortSignal?: AbortSignal,
  ): Promise<JoinOrganizationResponse> {
    return await this.service.JoinOrganization({ token }, abortSignal)
  }

  // transferResource transfers a resource to a typed principal owner.
  // newOwnerType is "account" or "organization". newOwnerId is the destination
  // principal id (account ULID or org ULID).
  public async transferResource(
    resourceId: string,
    newOwnerType: string,
    newOwnerId: string,
    abortSignal?: AbortSignal,
  ): Promise<TransferResourceResponse> {
    return await this.service.TransferResource(
      { resourceId, newOwnerType, newOwnerId },
      abortSignal,
    )
  }

  // listManagedBillingAccounts lists billing accounts the caller manages
  // (created_by_account_id = caller).
  public async listManagedBillingAccounts(
    abortSignal?: AbortSignal,
  ): Promise<ListManagedBillingAccountsResponse> {
    return await this.service.ListManagedBillingAccounts({}, abortSignal)
  }

  // redeemInvite redeems a platform invite code for the session's account.
  public async redeemInvite(
    code: string,
    abortSignal?: AbortSignal,
  ): Promise<RedeemInviteResponse> {
    return await this.service.RedeemInvite({ code }, abortSignal)
  }

  // createBillingAccount creates a new unassigned billing account managed by
  // the caller. The caller then runs checkout to activate it and separately
  // calls assignBillingAccount to bind it to a principal.
  public async createBillingAccount(
    displayName: string,
    abortSignal?: AbortSignal,
  ): Promise<string> {
    const resp = await this.service.CreateBillingAccount(
      { displayName },
      abortSignal,
    )
    return resp.billingAccountId ?? ''
  }

  // renameBillingAccount updates the display name on a billing account the
  // caller manages.
  public async renameBillingAccount(
    billingAccountId: string,
    displayName: string,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.RenameBillingAccount(
      { billingAccountId, displayName },
      abortSignal,
    )
  }

  // deleteBillingAccount permanently removes a canceled billing account the
  // caller manages once it is detached from every principal.
  public async deleteBillingAccount(
    billingAccountId: string,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.DeleteBillingAccount({ billingAccountId }, abortSignal)
  }

  // assignBillingAccount binds a billing account to a principal.
  // targetOwnerType is "account" or "organization". targetOwnerId is the
  // principal id.
  public async assignBillingAccount(
    billingAccountId: string,
    targetOwnerType: string,
    targetOwnerId: string,
    abortSignal?: AbortSignal,
  ): Promise<AssignBillingAccountResponse> {
    return await this.service.AssignBillingAccount(
      { billingAccountId, targetOwnerType, targetOwnerId },
      abortSignal,
    )
  }

  // detachBillingAccount clears the billing account assignment on a principal.
  public async detachBillingAccount(
    targetOwnerType: string,
    targetOwnerId: string,
    abortSignal?: AbortSignal,
  ): Promise<DetachBillingAccountResponse> {
    return await this.service.DetachBillingAccount(
      { targetOwnerType, targetOwnerId },
      abortSignal,
    )
  }

  // enrollSpaceMember enrolls an org member into a space by adding them as a participant.
  public async enrollSpaceMember(
    spaceId: string,
    accountId: string,
    role: SOParticipantRole,
    abortSignal?: AbortSignal,
  ): Promise<EnrollSpaceMemberResponse> {
    return await this.service.EnrollSpaceMember(
      { spaceId, accountId, role },
      abortSignal,
    )
  }

  // removeSpaceMember removes an org member from a space by removing them as a participant.
  public async removeSpaceMember(
    spaceId: string,
    accountId: string,
    abortSignal?: AbortSignal,
  ): Promise<RemoveSpaceMemberResponse> {
    return await this.service.RemoveSpaceMember(
      { spaceId, accountId },
      abortSignal,
    )
  }

  // resetSession resets a PIN-locked session.
  public async resetSession(
    request: ResetSessionRequest,
    abortSignal?: AbortSignal,
  ): Promise<void> {
    await this.service.ResetSession(request, abortSignal)
  }

  // getAdminJson reads one cloud administration route below /api/admin, such
  // as "accounts?limit=50", and returns its JSON body. The cloud answers only
  // accounts that hold the platform admin role.
  public async getAdminJson(
    path: string,
    abortSignal?: AbortSignal,
  ): Promise<string> {
    const resp = await this.service.GetAdminJson({ path }, abortSignal)
    return resp.body ?? ''
  }

  // startGlobeSession opens a globe session for the account, counted against
  // its daily globe allowance, or returns why none opened.
  public async startGlobeSession(
    abortSignal?: AbortSignal,
  ): Promise<StartGlobeSessionResponse> {
    return await this.service.StartGlobeSession({}, abortSignal)
  }

  // startDesktopSSOLink runs the native-owned desktop SessionDetails SSO-link
  // flow. The handler opens the system browser, waits on the cloud relay for
  // the OAuth result, and returns { provider, code } for LinkSSO completion.
  public async startDesktopSSOLink(
    request: StartDesktopSSOLinkRequest,
    abortSignal?: AbortSignal,
  ): Promise<StartDesktopSSOLinkResponse> {
    return await this.service.StartDesktopSSOLink(request, abortSignal)
  }

  // startDesktopPasskeyReauth runs the native-owned desktop passkey reauth
  // flow. The handler opens the system browser, waits on the cloud relay for
  // the browser-authenticated result, and returns the unwrap artifacts for the
  // existing unlock path. The stream's first message, which carries only the
  // ceremony URL, is skipped.
  public async startDesktopPasskeyReauth(
    request: StartDesktopPasskeyReauthRequest,
    abortSignal?: AbortSignal,
  ): Promise<StartDesktopPasskeyReauthResponse> {
    const stream = this.service.StartDesktopPasskeyReauth(request, abortSignal)
    for await (const msg of stream) {
      if (msg.encryptedBlob) {
        return msg
      }
    }
    throw new Error('desktop passkey reauth ended without a result')
  }

  // watchEmails streams the account's email list, emitting on changes.
  public watchEmails(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchEmailsResponse> {
    return this.service.WatchEmails({}, abortSignal)
  }

  // sendVerificationEmail sends a verification email to the given address.
  public async sendVerificationEmail(
    email: string,
    abortSignal?: AbortSignal,
  ): Promise<SendVerificationEmailResponse> {
    return await this.service.SendVerificationEmail({ email }, abortSignal)
  }

  // verifyEmailCode verifies a 6-digit code for in-app email verification.
  public async verifyEmailCode(
    email: string,
    code: string,
    abortSignal?: AbortSignal,
  ): Promise<VerifyEmailCodeResponse> {
    return await this.service.VerifyEmailCode({ email, code }, abortSignal)
  }

  // addEmail adds an email address and sends verification.
  public async addEmail(
    email: string,
    abortSignal?: AbortSignal,
  ): Promise<AddEmailResponse> {
    return await this.service.AddEmail({ email }, abortSignal)
  }

  // removeEmail removes an email address from the account.
  public async removeEmail(
    email: string,
    abortSignal?: AbortSignal,
  ): Promise<RemoveEmailResponse> {
    return await this.service.RemoveEmail({ email }, abortSignal)
  }

  // setPrimaryEmail promotes a verified email to primary. It rejects unverified
  // or unknown rows. Selecting an already-primary email is idempotent.
  public async setPrimaryEmail(
    email: string,
    abortSignal?: AbortSignal,
  ): Promise<SetPrimaryEmailResponse> {
    return await this.service.SetPrimaryEmail({ email }, abortSignal)
  }

  // lookupInviteCode resolves a short invite code to the full SOInviteMessage.
  public async lookupInviteCode(
    code: string,
    abortSignal?: AbortSignal,
  ): Promise<LookupInviteCodeResponse> {
    return await this.service.LookupInviteCode({ code }, abortSignal)
  }

  // processMailboxEntry accepts or rejects a mailbox entry.
  public async processMailboxEntry(
    spaceId: string,
    entryId: bigint,
    accept: boolean,
    abortSignal?: AbortSignal,
  ): Promise<ProcessMailboxEntryResponse> {
    return await this.service.ProcessMailboxEntry(
      { spaceId, entryId, accept },
      abortSignal,
    )
  }
}
