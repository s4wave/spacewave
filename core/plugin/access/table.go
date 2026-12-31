package plugin_access

import (
	"cmp"
	"slices"
)

// servicePolicyRule classifies one group of methods on one StarPC service.
type servicePolicyRule struct {
	// serviceID is the StarPC service identifier.
	serviceID string
	// policy is the access tier assigned to every method in methods.
	policy Policy
	// methods lists the method names governed by policy.
	methods []string
}

// methodPolicies is the single authoritative closed access table for plugins
// outside the host set. Every known Resource RPC method on the Spacewave core
// tree, Space-bound host services, and governed external typed-object services
// has one explicit Policy entry here.
//
// Any method or service absent from this map fails closed by default
// (ModeEnforce), unless the calling plugin serves the Resource itself. Unlisted
// methods on a service already represented here always fail closed, whoever
// serves the Resource and even when ModeLogOnly is active.
var methodPolicies = buildMethodPolicies(methodPolicyRules)

// knownServices indexes every service ID that has at least one entry in
// methodPolicies. It is derived once from methodPolicies so there is no second
// hand-kept service list.
var knownServices = buildKnownServices(methodPolicies)

// externalServices names external plugin-owned services explicitly classified
// in methodPolicies whose generated handlers live outside this repository.
var externalServices = []string{
	QuestionResourceServiceID,
	SittingResourceServiceID,
}

// methodPolicyRules declares every method classification compiled into
// methodPolicies.
var methodPolicyRules = []servicePolicyRule{
	// Root: own-account session listing/mounting, stateless hash helpers, and
	// anonymous read-only CDN access are open to plugins; provider lookup and
	// session metadata require session-gateway approval; lifecycle, state atoms,
	// aliases, diagnostics, and web listeners are host-only.
	{
		serviceID: "s4wave.root.RootResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"MountSession", "MountSessionByIdx", "ListSessions", "WatchSessions",
			"MarshalHash", "ParseHash", "HashSum", "HashValidate", "GetCdn",
		},
	},
	{
		serviceID: "s4wave.root.RootResourceService",
		policy:    PolicyGatewayGrant,
		methods: []string{
			"LookupProvider", "ListProviders", "GetSessionMetadata", "WatchSessionMetadata",
		},
	},
	{
		serviceID: "s4wave.root.RootResourceService",
		policy:    PolicyHostOnly,
		methods: []string{
			"MountApp", "WatchAllAccountStatuses", "UnlockSession", "DeleteSession",
			"MoveSession", "ResetSession", "AccessStateAtom", "WatchStateAtoms",
			"ListSpaceRootAliases", "WatchSpaceRootAliases", "UpsertSpaceRootAlias",
			"RemoveSpaceRootAlias", "WatchSpaceRootRuntime", "GetChangelog",
			"GatherMetrics", "GetDebugDb", "AccessWebListener", "WatchWebListeners",
			"StopWebListener", "WatchListenerStatus",
		},
	},

	// CDN: read-only anonymous CDN Space discovery and mount; cross-Space image
	// copy takes caller-supplied session_idx and dst_space_id and stays host-only.
	{
		serviceID: "s4wave.cdn.CdnResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"GetCdnSpaceId", "MountCdnSpace"},
	},
	{
		serviceID: "s4wave.cdn.CdnResourceService",
		policy:    PolicyHostOnly,
		methods:   []string{"CopyV86ImageToSpace"},
	},

	// Session: own-Space discovery, mounting, health, Space-scoped peer streams,
	// and own-Session status are open to plugins; Space lifecycle and invite
	// management require session-gateway approval; pairing, lock, account,
	// plugin approvals, storage backends, backups, and device retirement are
	// host-only.
	{
		serviceID: "s4wave.session.SessionResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"GetSessionInfo", "WatchResourcesList", "MountSharedObject",
			"WatchSharedObjectHealth", "WatchSyncStatus", "WatchLockState",
			"WatchDisplayName", "AccessPeerTransport",
		},
	},
	{
		serviceID: "s4wave.session.SessionResourceService",
		policy:    PolicyGatewayGrant,
		methods: []string{
			"CreateSpace", "CreateSpaceInvite", "JoinSpaceViaInvite",
			"RemoveSpaceParticipants", "LeaveSpace",
		},
	},
	{
		serviceID: "s4wave.session.SessionResourceService",
		policy:    PolicyHostOnly,
		methods: []string{
			"WatchStorageStats", "DeleteSpace", "RenameSpace", "SetLockMode",
			"SetDirectP2PEnabled", "SetBackgroundPlugin", "UnlockSession",
			"LockSession", "GeneratePairingCode", "CompletePairing",
			"SelectPairingAccount", "GetSASEmoji", "ConfirmSASMatch",
			"ConfirmPairing", "DeleteAccount", "AccessStateAtom", "WatchStateAtoms",
			"GetTransferInventory", "StartTransfer", "WatchTransferProgress",
			"CancelTransfer", "GetTransferStatus", "WatchPairingStatus",
			"ListSpaceInvites", "ListSpaceParticipants", "CheckSpaceLegacyGrants",
			"RotateSpaceKey", "RevokeSpaceInvite", "ResolveSpaceJoinRequest",
			"WithdrawSpaceJoinRequest", "CreateLocalPairingOffer",
			"AcceptLocalPairingOffer", "AcceptLocalPairingAnswer",
			"EnsureDeveloperSpace", "WatchDeveloperSpace", "SetAccountPlugin",
			"SetPluginApproval", "WatchPluginApprovals", "WatchStorageBackends",
			"CheckStorageBackend", "AddStorageBackend", "RemoveStorageBackend",
			"SetDefaultStorageBackend", "SetStorageBackendPricing",
			"SetSpaceBackup", "RunSpaceBackup", "WatchSpaceBackups",
			"SetKeepLinkedCopies", "WatchKeepLinkedCopies", "WatchSpaceStorage",
			"MoveSpaceStorage", "SetDisplayName", "PreviewSpaceLink",
			"ApproveSpaceLink", "RetireDevice", "StartNearbyPairing",
			"CancelNearbyPairing",
		},
	},

	// SharedObject self-enrollment, Spacewave cloud session, account, debugdb,
	// Spacewave cloud provider, system status, and trace are host-only; generic
	// and local provider services require session-gateway approval.
	{
		serviceID: "s4wave.session.SharedObjectSelfEnrollmentResourceService",
		policy:    PolicyHostOnly,
		methods:   []string{"WatchState", "Start", "Skip"},
	},
	{
		serviceID: "s4wave.session.SpacewaveSessionResourceService",
		policy:    PolicyHostOnly,
		methods: []string{
			"WatchOnboardingStatus", "CreateLinkedLocalSession", "GetLinkedLocalSession",
			"UnlinkLocalSession", "CreateCheckoutSession", "CancelCheckoutSession",
			"WatchSubscriptionStatus", "WatchBillingState", "WatchCheckoutStatus",
			"RefreshBillingState", "CancelSubscription", "ReactivateSubscription",
			"SetBillingSpendingLimit", "CreateBillingPortal", "CreateBillingAccount",
			"RedeemInvite", "ListManagedBillingAccounts", "AssignBillingAccount",
			"DetachBillingAccount", "RenameBillingAccount", "DeleteBillingAccount",
			"RequestDeleteNowEmail", "ConfirmDeleteNowCode", "UndoDeleteNow",
			"WatchOrganizations", "CreateOrganization", "WatchOrganizationState",
			"DeleteOrganization", "ResolveUsername", "CreateTargetedInvitation",
			"CreateSpaceTargetedInvitationByUsername", "AcceptSpaceTargetedInvitation",
			"CreateOrganizationTargetedInvitationByUsername", "AcceptOrganizationTargetedInvitation",
			"ListTargetedInvitations", "WatchTargetedInvitations", "GetTargetedInvitation",
			"RevokeTargetedInvitation", "ProcessTargetedInvitation", "CreateOrgInvite",
			"JoinOrganization", "RevokeOrgInvite", "LeaveOrganization",
			"RemoveOrgMember", "UpdateOrganization", "TransferResource",
			"RepairSharedObject", "RetrySharedObjectConfigChange",
			"ReinitializeSharedObject", "SetSpacePublicRead",
			"MountSharedObjectSelfEnrollment", "WatchEmails", "SendVerificationEmail",
			"VerifyEmailCode", "AddEmail", "RemoveEmail", "SetPrimaryEmail",
			"EnrollSpaceMember", "RemoveSpaceMember", "LookupInviteCode",
			"ProcessMailboxEntry", "StartDesktopSSOLink", "StartDesktopPasskeyReauth",
			"EnrollForHandoff", "ApproveGuestSpaceLink", "ResetSession",
			"GetAdminJson", "StartGlobeSession",
		},
	},
	{
		serviceID: "s4wave.account.AccountResourceService",
		policy:    PolicyHostOnly,
		methods: []string{
			"WatchAccountInfo", "WatchAuthMethods", "WatchSessions",
			"WatchKeybindingOverrides", "ReplaceKeybindingOverrideSet",
			"AddAuthMethod", "RemoveAuthMethod", "SetSecurityLevel", "RevokeSession",
			"GenerateBackupKey", "ChangePassword", "WatchEntityKeypairs",
			"UnlockEntityKeypair", "SignWithEntityKeypair", "LockEntityKeypair",
			"LockAllEntityKeypairs", "SSOCodeExchange", "LinkSSO",
			"StartDesktopPasskeyRegister", "StartDesktopPasskeyRegisterHandoff",
			"PasskeyRegisterOptions", "PasskeyRegisterVerify",
		},
	},
	{
		serviceID: "s4wave.debugdb.DebugDbResourceService",
		policy:    PolicyHostOnly,
		methods:   []string{"GetStorageInfo", "StartBenchmark"},
	},
	{
		serviceID: "s4wave.debugdb.DebugDbBenchmarkService",
		policy:    PolicyHostOnly,
		methods:   []string{"WatchProgress", "GetResults"},
	},
	{
		serviceID: "s4wave.provider.ProviderResourceService",
		policy:    PolicyGatewayGrant,
		methods:   []string{"GetProviderInfo", "AccessProviderAccount"},
	},
	{
		serviceID: "s4wave.provider.local.LocalProviderResourceService",
		policy:    PolicyGatewayGrant,
		methods:   []string{"CreateAccount", "AttachAccount", "CompleteSpaceLinkEnrollment"},
	},
	{
		serviceID: "s4wave.provider.spacewave.SpacewaveProviderResourceService",
		policy:    PolicyHostOnly,
		methods: []string{
			"GetCloudProviderConfig", "GetLinkedCloudSession", "GenerateAuthKeypairs",
			"WrapPemWithPin", "UnwrapPemWithPin", "GeneratePasskeyPrfSalt",
			"WrapWithPasskeyPrf", "UnwrapWithPasskeyPrf", "CreateAccount",
			"LoginAccount", "LoginAccountWithProgress", "LoginOrCreateAccount",
			"LoginWithEntityKey", "ReauthenticateSession", "MountLinkedDeviceSession",
			"StartBrowserHandoff", "SSOCodeExchange", "PrepareBrowserSSO",
			"SSONonceExchange", "StartDesktopSSO", "ConfirmDesktopSSO",
			"PasskeyCheckUsername", "PasskeyRegisterChallenge", "PasskeyConfirmSignup",
			"PasskeyAuthOptions", "PasskeyAuthVerify", "StartDesktopPasskey",
			"ConfirmDesktopPasskey", "RelayDesktopPasskey", "RequestRecoveryEmail",
			"RecoverVerify", "RecoverExecute",
		},
	},
	{
		serviceID: "s4wave.status.SystemStatusService",
		policy:    PolicyHostOnly,
		methods: []string{
			"WatchControllers", "WatchDirectives", "WatchPlugins",
			"WatchNetworkStats", "ReportRecoveryStatus", "WatchRecoveryStatus",
		},
	},
	{
		serviceID: "s4wave.trace.TraceService",
		policy:    PolicyHostOnly,
		methods: []string{
			"StartTrace", "StopTrace", "CaptureCPUProfile",
			"CaptureMemoryProfile", "CaptureGoroutineProfile", "GetCacheStats",
		},
	},

	// SharedObject: operations on a SharedObject handle the caller mounted,
	// which the Resource server enforces.
	{
		serviceID: "s4wave.sobject.SharedObjectResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"WatchSharedObjectHealth", "WatchSharedObjectParticipation",
			"OpenReadCheckpoint", "MountSharedObjectBody", "GetSharedObjectTrim",
			"InspectSharedObjectOrder",
		},
	},

	// Space: read/mount operations on the caller's mounted Space are open;
	// Secret create/read/write require a Space Secret grant; Secret participant
	// management, Secret deletion, plugin/manifest deployment, quorum recovery,
	// sneakernet export/import, and folder links stay host-only.
	{
		serviceID: "s4wave.space.SpaceResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"WatchSpaceState", "WatchProcessBindings", "WatchSpaceSharingState",
			"AccessWorld", "MountSpaceContents", "HoldNodeTypePlugins",
			"WatchSpaceBackfill", "WatchQuorumHealth", "GetSneakernetPackStatus",
		},
	},
	{
		serviceID: "s4wave.space.SpaceResourceService",
		policy:    PolicySecretGrant,
		methods:   []string{"CreateSecret", "ReadSecretPayload", "WriteSecretPayload"},
	},
	{
		serviceID: "s4wave.space.SpaceResourceService",
		policy:    PolicyHostOnly,
		methods: []string{
			"AddSecretParticipant", "DeleteSecret", "DeployManifests",
			"AddSpacePlugin", "ImportSpacePlugin", "RemoveSpacePlugin",
			"BuildSpacePlugin", "FetchPluginRepository", "ValidatePluginRepository",
			"UpdatePluginRepository", "OpenPluginFrontend", "SetSpaceSequencer",
			"SetSpaceControl", "SetSpaceBackfill", "SetSpaceRoster",
			"ApproveSpaceChange", "ExecuteQuorumRecovery", "CreateRecoveryShares",
			"ConfirmRecoveryShares", "ExportSneakernetPack", "ImportSneakernetPack",
			"LinkFolder", "ResetFolderRoot",
		},
	},

	// Space contents: binding and state watches on a mounted handle are open;
	// restarting plugins stays host-only.
	{
		serviceID: "s4wave.space.SpaceContentsResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchState", "SetProcessBinding", "BindAttachedRpcService"},
	},
	{
		serviceID: "s4wave.space.SpaceContentsResourceService",
		policy:    PolicyHostOnly,
		methods:   []string{"RestartPlugin"},
	},

	// World, storage, UnixFS, registries, and built-in typed-object services
	// served beneath mounted Spaces, World engines, and the root capability
	// registries. Handle ownership, Space pinning, and World write guards bound
	// each call.
	{
		serviceID: "s4wave.block.cursor.BlockCursorResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"Fetch", "SetBlock", "FollowRef", "GetRef", "IsDirty", "MarkDirty",
			"GetBlock", "Unmarshal", "IsSubBlock", "FollowSubBlock", "SetAsSubBlock",
			"ClearRef", "ClearAllRefs", "SetRef", "GetExistingRef", "GetAllRefs",
			"Detach", "DetachTransaction", "DetachRecursive", "Parents",
		},
	},
	{
		serviceID: "s4wave.block.transaction.BlockTransactionResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"Write", "GetRootCursor"},
	},
	{
		serviceID: "s4wave.bucket_lookup.BucketLookupCursorResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"GetRef", "FollowRef", "GetBlock", "PutBlock", "PutBlockBatch",
			"GetBlockExistsBatch", "BuildTransaction", "BuildTransactionAtRef",
			"Clone", "Release", "Unmarshal",
		},
	},
	{
		serviceID: "block.rpc.BlockStore",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"GetHashType", "GetSupportedFeatures", "PutBlock", "PutBlockBatch",
			"GetBlock", "GetBlockExists", "GetBlockExistsBatch", "RmBlock",
			"StatBlock", "Sync",
		},
	},
	{
		serviceID: "bucket.store.rpc.BucketStore",
		policy:    PolicyAnyPlugin,
		methods:   []string{"GetBucketConfig", "ApplyBucketConfig", "GetBucketInfo", "ListBucketInfo"},
	},
	{
		serviceID: "object.rpc.ObjectStore",
		policy:    PolicyAnyPlugin,
		methods:   []string{"ObjectStoreRpc", "DeleteObjectStore"},
	},
	{
		serviceID: "volume.rpc.ProxyVolume",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"GetVolumeInfo", "GetCoordinatorCapability", "WatchCoordinatorEvents",
			"GetCoordinatorSnapshot", "TryAcquireCoordinatorWriteLease",
			"WaitAcquireCoordinatorWriteLease", "RefreshCoordinatorWriteLease",
			"PublishCoordinatorWriteLease", "ReleaseCoordinatorWriteLease",
			"GetPeerPriv", "GetStorageStats", "GetBucketRoot", "ListBucketRoots",
			"SetBucketRoots", "GetHoldsRoots", "HoldPin", "HoldStage",
			"PrepareStagedBlock", "PrepareStagedBlockBatch", "ReleaseStageRoots",
			"HoldStageCompleteRoots", "MarkRootsComplete", "RootsComplete",
		},
	},
	{
		serviceID: "stream.api.StreamService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"ForwardStreams", "ListenStreams", "AcceptStream", "DialStream"},
	},
	{
		serviceID: "s4wave.camera.CameraResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchCamera", "WatchFrames"},
	},
	{
		serviceID: "s4wave.canvas.CanvasResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"GetCanvasState", "UpdateCanvas", "WatchCanvasState"},
	},
	{
		serviceID: "spacewave.chat.rpc.ChatResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"GetChannelInfo", "WatchChannelInfo", "GetState", "GetMessage",
			"ListMessages", "ListThreads", "WatchMessages", "SendMessage",
			"AttachEnvelope", "GetReadPositions", "UpdateReadPosition",
			"WatchReadPositions", "UpdateModerators",
		},
	},
	{
		serviceID: "s4wave.command.registry.CommandRegistryResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"RegisterCommand", "SetActive", "SetEnabled", "WatchCommands",
			"GetSubItems", "InvokeCommand",
		},
	},
	{
		serviceID: "s4wave.configtype.registry.ConfigTypeRegistryResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"RegisterConfigType", "WatchConfigTypes"},
	},
	{
		serviceID: "s4wave.device.DeviceResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"WatchDeviceState", "WatchDeviceAvailability", "ReportDeviceStatus",
			"AccessCheckoutRoot", "AccessOSServices", "AccessPaper",
		},
	},
	{
		serviceID: "s4wave.display.DisplayResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchDisplay", "ConnectDisplay"},
	},
	{
		serviceID: "s4wave.flowgraph.FlowgraphResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"OpenNodePort", "GetFlowgraph", "UpdateFlowgraph", "WatchFlowgraph",
			"ListFlowgraphChanges", "RestoreFlowgraphRevision", "WatchNodeTrack",
			"WatchFlowgraphRuns", "WatchFlowgraphRun", "PauseFlowgraphRun",
			"CancelFlowgraphRun", "PreviewFlowgraphRunResume", "ResumeFlowgraphRun",
			"PrepareFlowgraphRevision", "ListFlowgraphPreparedRevisions",
			"WithdrawFlowgraphPreparedRevision", "PreviewFlowgraphRuleOnRecording",
			"GetFlowgraphCatalog", "WatchFlowgraphValue",
		},
	},
	{
		serviceID: "s4wave.flowgraph.eventsource.EventSourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchEvents"},
	},
	{
		serviceID: "s4wave.flowgraph.registry.NodeTypeRegistryResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"RegisterNodeType"},
	},
	{
		serviceID: "s4wave.git.GitRepoResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"ListRefs", "ResolveRef", "GetRepoInfo", "GetTreeResource",
			"GetRepoFilesystemResource", "Log", "GetCommit", "GetDiffStat",
			"GetDiffPatch", "ListTreeChanges", "ReadBlobs", "CreateBranch",
			"DeleteBranch",
		},
	},
	{
		serviceID: "s4wave.git.GitWorktreeResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"GetWorktreeInfo", "GetRepoResource", "GetWorkdirResource", "WatchStatus",
			"StageFiles", "UnstageFiles", "CommitFiles", "ListIndexEntries",
			"ListStagedChanges", "Checkout",
		},
	},
	{
		serviceID: "kvtx.rpc.Kvtx",
		policy:    PolicyAnyPlugin,
		methods:   []string{"KvtxTransaction", "KvtxTransactionRpc", "Watch"},
	},
	{
		serviceID: "kvtx.rpc.KvtxOps",
		policy:    PolicyAnyPlugin,
		methods:   []string{"KeyCount", "KeyData", "KeyExists", "SetKey", "DeleteKey", "ScanPrefix", "Iterate"},
	},
	{
		serviceID: "s4wave.layout.LayoutHost",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchLayoutModel", "NavigateTab", "ReplaceTab", "AddTab"},
	},
	{
		serviceID: "s4wave.objecttype.registry.ObjectTypeRegistryResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"RegisterObjectType", "WatchObjectTypes"},
	},
	{
		serviceID: "s4wave.org.OrgResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchOrgState"},
	},
	{
		serviceID: "s4wave.plugin.registration.RegistrationService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"Prepare"},
	},
	{
		serviceID: "s4wave.plugin.registration.GenerationService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"Activate"},
	},
	{
		serviceID: "s4wave.process.PersistentExecutionService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"Execute"},
	},
	{
		serviceID: "s4wave.prom.PromQueryResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"Query", "LabelNames", "LabelValues", "WatchTargets"},
	},
	{
		serviceID: "s4wave.prom.PromDashboardResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchDashboard", "PutPanel", "RemovePanel", "MovePanel", "CreateTarget"},
	},
	{
		serviceID: "s4wave.quickstart.registry.QuickstartRegistryResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"RegisterQuickstart", "ListQuickstarts", "WatchQuickstarts", "ExecuteQuickstart"},
	},
	{
		serviceID: "s4wave.sandbox.SandboxResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"ConnectTerminal", "TunnelCDP", "StartCommand", "AwaitCommand",
			"WriteCommandStdin", "CancelCommand", "ListCommands",
		},
	},
	{
		serviceID: "s4wave.secret.SecretResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchState", "BeginReadPayload", "ReadPayload"},
	},
	{
		serviceID: "s4wave.space.bridge.CrossSpaceBridgeService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchReach", "OpenWorldView", "OpenService"},
	},
	{
		serviceID: "sql.rpc.Sql",
		policy:    PolicyAnyPlugin,
		methods:   []string{"SqlTransaction", "SqlTransactionRpc"},
	},
	{
		serviceID: "sql.rpc.SqlOps",
		policy:    PolicyAnyPlugin,
		methods:   []string{"Exec", "Query"},
	},
	{
		serviceID: "s4wave.sql.query_result.SqlQueryResultResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"GetResultGrid"},
	},
	{
		serviceID: "s4wave.sql.query.SqlQueryResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"Initialize", "GetQueryText", "SetQueryText", "SetParameters", "Run"},
	},
	{
		serviceID: "s4wave.sql.schema.SqlSchemaResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"GetSchema", "ListTables"},
	},
	{
		serviceID: "s4wave.sql.table_view.SqlTableViewResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"GetTableView", "GetDriverCapability", "FetchRows", "UpdateRow"},
	},
	{
		serviceID: "s4wave.sql.workbench.SqlWorkbenchResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"Initialize", "GetWorkbench", "AddPin", "RemovePin", "SetLayout"},
	},
	{
		serviceID: "s4wave.sshhost.SshHostResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchSshHostState"},
	},
	{
		serviceID: "s4wave.terminal.TerminalResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchTerminalState", "ConnectTerminal"},
	},
	{
		serviceID: "s4wave.testbed.TestbedResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"CreateWorld", "MarkTestResult", "AccessStateAtom"},
	},
	{
		serviceID: "s4wave.timeseries.TimeSeriesResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchSegments"},
	},
	{
		serviceID: "s4wave.unixfs.FSHandleResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"Lookup", "LookupPath", "ReadAt", "ReadStream", "WriteAt", "Truncate",
			"Sync", "GetSize", "GetFileInfo", "GetNodeType", "Readdir", "Mknod",
			"Remove", "MkdirAll", "Rename", "Clone", "Readlink", "UploadFile",
			"UploadTree", "WatchReaddir", "WatchFiles",
		},
	},
	{
		serviceID: "unixfs.rpc.FSCursorService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"FSCursorClient", "GetProxyCursor", "GetCursorOps", "ReleaseFSCursor",
			"OpsGetPermissions", "OpsSetPermissions", "OpsGetSize",
			"OpsGetModTimestamp", "OpsSetModTimestamp", "OpsReadAt",
			"OpsGetOptimalWriteSize", "OpsWriteAt", "OpsTruncate", "OpsLookup",
			"OpsReaddirAll", "OpsMknod", "OpsMknodWithContent", "OpsSymlink",
			"OpsReadlink", "OpsCopyTo", "OpsCopyFrom", "OpsMoveTo", "OpsMoveFrom",
			"OpsRemove",
		},
	},
	{
		serviceID: "unixfs.v86fs.V86fsService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"RelayV86fs"},
	},
	{
		serviceID: "s4wave.viewer.registry.ViewerRegistryResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"RegisterViewer", "ListViewers", "WatchViewers"},
	},
	{
		serviceID: "s4wave.vm.V86RuntimeStatusService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"ReportStatus"},
	},
	{
		serviceID: "s4wave.wizard.ObjectWizardRegistryResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"RegisterWizard", "ListWizards", "WatchWizards"},
	},
	{
		serviceID: "s4wave.wizard.WizardResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchWizardState", "UpdateWizardState", "StartGitClone", "WatchGitCloneProgress"},
	},
	{
		serviceID: "s4wave.world.EngineResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"GetEngineInfo", "GetWorldRootSnapshot", "WatchWorldRootSnapshots",
			"SetRetainedRoot", "NewTransaction", "ExecuteWorldOp",
			"ExecuteWorldBatch", "Sync", "SyncThrough", "GetSeqno", "WaitSeqno",
			"WatchChanges", "WaitObjectRev", "BuildStorageCursor",
			"AccessWorldState", "StageWorldState", "WatchTypeCounts",
			"SearchObjectsWithType",
		},
	},
	{
		serviceID: "s4wave.world.WorldStageResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"BuildStorageCursor", "AccessWorldState", "ReleaseRoots"},
	},
	{
		serviceID: "s4wave.world.WorldStateResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"CompareObjectRecords", "GetReadOnly", "Sync", "GetSeqno", "WaitSeqno",
			"BuildStorageCursor", "AccessWorldState", "StageWorldState",
			"OpenNestedWorld", "OpenOuterWorld", "CreateObject", "GetObject",
			"IterateObjects", "ListObjects", "RenameObject", "DeleteObject",
			"DeleteObjectsBatch", "SetGraphQuad", "DeleteGraphQuad",
			"LookupGraphQuads", "LookupGraphQuadsBatch", "ListGraphEdgeBuckets",
			"ListObjectsWithType", "GetObjectRootRefsBatch",
			"GetObjectMetadataBatch", "GetObjectBodiesBatch", "QueryGraphPath",
			"DeleteGraphObject", "ApplyWorldOp", "ListTypeCounts",
			"WatchTypeCounts", "SearchObjectsWithType", "InspectObjectStorage",
			"ListObjectChangelog",
		},
	},
	{
		serviceID: "s4wave.world.WatchWorldStateResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchWorldState"},
	},
	{
		serviceID: "s4wave.world.TxResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"CommitTx", "Discard", "EndCommitWait"},
	},
	{
		serviceID: "s4wave.world.ObjectIteratorResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"Err", "Valid", "Key", "Next", "Seek", "Close"},
	},
	{
		serviceID: "s4wave.world.GraphPathQueryResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"Next", "Close"},
	},
	{
		serviceID: "s4wave.world.ObjectStateResourceService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"GetKey", "GetRootRef", "GetModSeqno", "SetRootRef", "AccessWorldState",
			"ApplyObjectOp", "IncrementRev", "WaitRev",
		},
	},
	{
		serviceID: "s4wave.world.TypedObjectResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"AccessTypedObject", "WatchTypedObject"},
	},
	{
		serviceID: "s4wave.worldop.registry.WorldOpRegistryResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"RegisterWorldOp", "WatchWorldOps"},
	},

	// Printers and scanners act through a Device whose owner shares them with
	// the Space, as cameras and terminals do.
	{
		serviceID: "s4wave.paper.PrinterResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchPrinter", "Print"},
	},
	{
		serviceID: "s4wave.paper.ScannerResourceService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchScanner", "Scan", "BuildPdf"},
	},
	// Paper services forwarded by DeviceResource.AccessPaper, which already pins
	// each to the Device's paper capability.
	{
		serviceID: "paper.printer.PrinterService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchPrinters", "Print"},
	},
	{
		serviceID: "paper.scanner.ScannerService",
		policy:    PolicyAnyPlugin,
		methods:   []string{"WatchScanners", "Scan"},
	},
	// OS services forwarded by DeviceResource.AccessOSServices, which already
	// pins each service to the Space-scoped os-host capability.
	{
		serviceID: "os.build.service.OSBuildService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"PlanBuild", "StartBuild", "WatchBuildRun", "CancelBuildRun",
			"InspectArtifactTree", "PromoteArtifact", "ListBuildRuns",
			"SubmitPlanBuild", "SubmitStartBuild", "WatchBuildOperation",
			"WatchBuildTaskLogs", "BrowseRunTree", "ReadRunFile",
		},
	},
	{
		serviceID: "os.sources.service.OSSourcesService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"InspectWorkspaceSources", "PreviewProviderChange",
			"ApplyProviderSelection", "StageAndAssembleHandoff", "WatchHandoff",
			"InspectHandoff", "PromoteHandoff",
		},
	},
	{
		serviceID: "os.workspace.WorkspaceAuthoringService",
		policy:    PolicyAnyPlugin,
		methods: []string{
			"ImportProject", "PreviewLayers", "GetCatalog", "StreamCatalog",
			"ResolveDraft", "SaveDraft", "WatchAuthoringState",
		},
	},

	// Question and Sitting authority on owner-lent engines (GLaDOS PR 764
	// boundary): since GLaDOS PR 764, a local Space lists its owner under the
	// SharedObject peer and GLaDOS admits the owner by participant role,
	// matching cloud Spaces. When core lends the owner's World engine to a
	// plugin (through SpaceResource.AccessWorld, SpaceWorldServiceID, or an
	// attached engine in objecttype/quickstart/worldop bridges), that lent
	// engine carries the owner's participant lookup. Without explicit entries
	// here, any plugin lent the owner's engine could call AccessTypedObject
	// and answer a Question or drive a Sitting on the owner's behalf.
	//
	// Policy decision: non-host plugins may read and watch Questions on a lent
	// engine whose World they can already read, but answering or escalating a
	// Question and every Sitting mutation (Apply, SetQuietHours,
	// MarkNotWorthIt, SubscribePush, UnsubscribePush) are explicitly host-only
	// and stay refused even in ModeLogOnly. Direct owner calls (no
	// PluginCaller) and host-set plugins remain admitted.
	{
		serviceID: QuestionResourceServiceID,
		policy:    PolicyAnyPlugin,
		methods:   []string{"ListQuestions", "WatchQuestions"},
	},
	{
		serviceID: QuestionResourceServiceID,
		policy:    PolicyHostOnly,
		methods:   []string{"Answer", "EscalateQuestion"},
	},
	{
		serviceID: SittingResourceServiceID,
		policy:    PolicyHostOnly,
		methods: []string{
			"Apply", "SetQuietHours", "MarkNotWorthIt",
			"SubscribePush", "UnsubscribePush",
		},
	},
}

// Lookup returns the explicit Policy for serviceID/methodID and whether the
// method is present in the closed table.
func Lookup(serviceID, methodID string) (Policy, bool) {
	p, ok := methodPolicies[Method(serviceID, methodID)]
	return p, ok
}

// IsKnownService reports whether serviceID has at least one classified method
// in the closed table.
func IsKnownService(serviceID string) bool {
	_, ok := knownServices[serviceID]
	return ok
}

// AllMethods returns every method classified in the closed table, sorted by
// service ID and method ID.
func AllMethods() []MethodKey {
	out := make([]MethodKey, 0, len(methodPolicies))
	for key := range methodPolicies {
		out = append(out, key)
	}
	slices.SortFunc(out, func(a, b MethodKey) int {
		if c := cmp.Compare(a.ServiceID, b.ServiceID); c != 0 {
			return c
		}
		return cmp.Compare(a.MethodID, b.MethodID)
	})
	return out
}

// ExternalServiceIDs returns a copy of the external plugin-owned service IDs
// explicitly classified in the closed table.
func ExternalServiceIDs() []string {
	return slices.Clone(externalServices)
}

// buildMethodPolicies compiles rules into the closed lookup table and panics
// if any service/method pair is classified twice.
func buildMethodPolicies(rules []servicePolicyRule) map[MethodKey]Policy {
	out := make(map[MethodKey]Policy, 512)
	for _, rule := range rules {
		for _, methodID := range rule.methods {
			key := Method(rule.serviceID, methodID)
			if _, dup := out[key]; dup {
				panic("plugin_access: duplicate policy entry for " + key.String())
			}
			out[key] = rule.policy
		}
	}
	return out
}

// buildKnownServices derives the set of known service IDs from table.
func buildKnownServices(table map[MethodKey]Policy) map[string]struct{} {
	out := make(map[string]struct{}, 96)
	for key := range table {
		out[key.ServiceID] = struct{}{}
	}
	return out
}
