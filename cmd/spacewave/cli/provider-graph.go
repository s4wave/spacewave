//go:build !js

package spacewave_cli

import (
	"context"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	provider_graph "github.com/s4wave/spacewave/core/provider/graph"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	s4wave_account "github.com/s4wave/spacewave/sdk/account"
	s4wave_provider "github.com/s4wave/spacewave/sdk/provider"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// providerGraphEdge represents one directed World graph quad in the provider
// graph projection.
type providerGraphEdge struct {
	subject   string
	predicate string
	object    string
}

// newProviderGraphCommand builds the read-only provider graph inspection command.
func newProviderGraphCommand() *cli.Command {
	// Bind daemon connection and output format flags.
	var statePath string
	var sessionIdx uint
	return &cli.Command{
		Name:      "graph",
		Usage:     "inspect a provider's typed World graph",
		ArgsUsage: "[provider-id]",
		Flags:     clientFlags(&statePath, &sessionIdx),
		Action: func(c *cli.Context) error {
			providerID := c.Args().First()
			if providerID == "" {
				providerID = provider_local.ProviderID
			}
			return runProviderGraph(c, statePath, c.String("output"), providerID)
		},
	}
}

// runProviderGraph connects to the daemon, builds a read-only provider graph
// snapshot, and writes it in text, JSON, or YAML format.
func runProviderGraph(c *cli.Context, statePath, outputFormat, providerID string) error {
	// Connect to the daemon and verify the requested provider is registered.
	ctx := c.Context
	return withDaemonClient(ctx, c, statePath, func(client *sdkClient) error {
		// Look up the target provider service and verify it responds.
		providerSvc, providerCleanup, err := client.lookupProvider(ctx, providerID)
		if err != nil {
			return err
		}
		defer providerCleanup()
		if _, err := providerSvc.GetProviderInfo(ctx, &s4wave_provider.GetProviderInfoRequest{}); err != nil {
			return errors.Wrap(err, "get provider info")
		}

		// Collect the provider's typed graph snapshot and render it.
		snap, err := collectProviderGraphSnapshot(ctx, client, providerID)
		if err != nil {
			return err
		}
		return writeProviderGraph(os.Stdout, snap, outputFormat)
	})
}

// collectProviderGraphSnapshot queries daemon sessions, accounts, Spaces, and
// storage placements for providerID into a secret-free provider_graph.Snapshot.
func collectProviderGraphSnapshot(ctx context.Context, client *sdkClient, providerID string) (*provider_graph.Snapshot, error) {
	// Classify provider kind and seed the root Provider object.
	kind := "cloud"
	if providerID == provider_local.ProviderID {
		kind = "local"
	}
	snap := &provider_graph.Snapshot{
		Provider: &provider_graph.Provider{
			ProviderId: providerID,
			Kind:       kind,
		},
	}

	// Group active daemon sessions belonging to providerID by account ID.
	sessions, err := client.listSessions(ctx, "list sessions")
	if err != nil {
		return nil, err
	}
	type acctSessions struct {
		firstIdx   uint32
		sessionIDs []string
	}
	byAcct := make(map[string]*acctSessions)
	var acctOrder []string
	for _, s := range sessions {
		ref := s.GetSessionRef().GetProviderResourceRef()
		if ref.GetProviderId() != providerID {
			continue
		}
		acctID := ref.GetProviderAccountId()
		entry, ok := byAcct[acctID]
		if !ok {
			entry = &acctSessions{firstIdx: s.GetSessionIndex()}
			byAcct[acctID] = entry
			acctOrder = append(acctOrder, acctID)
		}
		if sessionID := ref.GetId(); sessionID != "" {
			entry.sessionIDs = append(entry.sessionIDs, sessionID)
		}
	}
	slices.Sort(acctOrder)

	// Collect account metadata, sessions, Spaces, and block stores per account.
	seenStores := make(map[string]struct{})
	for _, acctID := range acctOrder {
		entry := byAcct[acctID]
		acct := &provider_graph.Account{AccountId: acctID}
		if acctSvc, cleanup, err := client.accessAccount(ctx, providerID, acctID); err == nil {
			if strm, err := acctSvc.WatchAccountInfo(ctx, &s4wave_account.WatchAccountInfoRequest{}); err == nil {
				if info, err := strm.Recv(); err == nil {
					acct.PrimaryPeerId = info.GetEntityId()
				}
			}
			cleanup()
		}
		snap.Accounts = append(snap.Accounts, acct)

		// The local snapshot identifies each session by its session ID, which is
		// what the session list holds. It carries the ID in PeerId.
		slices.Sort(entry.sessionIDs)
		for _, sessionID := range slices.Compact(entry.sessionIDs) {
			snap.Sessions = append(snap.Sessions, &provider_graph.Session{
				PeerId:    sessionID,
				AccountId: acctID,
			})
		}

		// Mount one session for this account to inspect its Spaces and storage backends.
		sess, err := client.mountSession(ctx, entry.firstIdx)
		if err != nil {
			continue
		}
		collectSessionSpacesIntoSnapshot(ctx, sess, acctID, kind, seenStores, snap)
		sess.Release()
	}
	return snap, nil
}

// collectSessionSpacesIntoSnapshot appends an account's Spaces and backing
// BlockStores to snap using the mounted session's read-only watches.
func collectSessionSpacesIntoSnapshot(
	ctx context.Context,
	sess *s4wave_session.Session,
	acctID, defaultKind string,
	seenStores map[string]struct{},
	snap *provider_graph.Snapshot,
) {
	// Map configured storage backend IDs to their backend kind (never credentials).
	backendKinds := make(map[string]string)
	if resp, err := readStorageBackends(ctx, sess); err == nil {
		for _, info := range resp.GetStorageBackends() {
			b := info.GetBackend()
			backendKinds[b.GetId()] = storageBackendKind(b)
		}
	}

	// Read the session's Space list and record each SharedObject and BlockStore.
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	strm, err := sess.WatchResourcesList(watchCtx)
	if err != nil {
		return
	}
	resp, err := strm.Recv()
	if err != nil {
		return
	}
	for _, sp := range resp.GetSpacesList() {
		ref := sp.GetEntry().GetRef()
		soID := ref.GetProviderResourceRef().GetId()
		if soID == "" {
			continue
		}
		bsID := ref.GetBlockStoreId()
		if bsID == "" {
			bsID = soID
		}
		var backendID string
		if placement := readSpaceStorage(ctx, sess, soID); placement != nil {
			backendID = placement.GetStorageBackendId()
		}
		bsKind := defaultKind
		if k, ok := backendKinds[backendID]; ok {
			bsKind = k
		}
		if _, exists := seenStores[bsID]; !exists {
			seenStores[bsID] = struct{}{}
			snap.BlockStores = append(snap.BlockStores, &provider_graph.BlockStore{
				BlockStoreId:     bsID,
				OwnerAccountId:   acctID,
				BackendKind:      bsKind,
				StorageBackendId: backendID,
			})
		}
		snap.SharedObjects = append(snap.SharedObjects, &provider_graph.SharedObject{
			ObjectId:         soID,
			OwnerAccountId:   acctID,
			BlockStoreId:     bsID,
			StorageBackendId: backendID,
		})
	}
}

// storageBackendKind classifies a StorageBackend without inspecting credentials.
func storageBackendKind(b *account_settings.StorageBackend) string {
	// Match the same backend kind classification as core/provider/local.
	switch {
	case b.GetS3().SizeVT() != 0:
		return "s3"
	case b.GetSql().SizeVT() != 0:
		return "sql"
	case b.GetFtps().SizeVT() != 0:
		return "ftps"
	case b.GetGdrive().SizeVT() != 0:
		return "gdrive"
	default:
		return "local"
	}
}

// buildProviderGraphEdges derives the canonical World graph quads for snap
// matching provider_graph.ProjectSnapshot.
func buildProviderGraphEdges(snap *provider_graph.Snapshot) []providerGraphEdge {
	// Collect Provider -> Account, Session -> Account, and Keypair -> Account edges.
	var edges []providerGraphEdge
	if snap == nil {
		return edges
	}
	provKey := provider_graph.ProviderKey(snap.Provider.GetProviderId())
	for _, acct := range snap.Accounts {
		if acct.GetAccountId() != "" {
			edges = append(edges, providerGraphEdge{
				subject:   provKey,
				predicate: provider_graph.PredicateProviderAccount,
				object:    provider_graph.AccountKey(acct.GetAccountId()),
			})
		}
	}
	for _, sess := range snap.Sessions {
		if sess.GetPeerId() != "" && sess.GetAccountId() != "" {
			edges = append(edges, providerGraphEdge{
				subject:   provider_graph.SessionKey(sess.GetPeerId()),
				predicate: provider_graph.PredicateAccount,
				object:    provider_graph.AccountKey(sess.GetAccountId()),
			})
		}
	}
	for _, kp := range snap.Keypairs {
		if kp.GetPeerId() != "" && kp.GetAccountId() != "" {
			edges = append(edges, providerGraphEdge{
				subject:   provider_graph.KeypairKey(kp.GetPeerId()),
				predicate: provider_graph.PredicateAccount,
				object:    provider_graph.AccountKey(kp.GetAccountId()),
			})
		}
	}

	// Collect BlockStore -> Account and SharedObject -> Account/BlockStore edges.
	for _, bs := range snap.BlockStores {
		if bs.GetBlockStoreId() != "" && bs.GetOwnerAccountId() != "" {
			edges = append(edges, providerGraphEdge{
				subject:   provider_graph.BlockStoreKey(bs.GetBlockStoreId()),
				predicate: provider_graph.PredicateOwner,
				object:    provider_graph.AccountKey(bs.GetOwnerAccountId()),
			})
		}
	}
	for _, so := range snap.SharedObjects {
		if so.GetObjectId() == "" {
			continue
		}
		soKey := provider_graph.SharedObjectKey(so.GetObjectId())
		if so.GetOwnerAccountId() != "" {
			edges = append(edges, providerGraphEdge{
				subject:   soKey,
				predicate: provider_graph.PredicateOwner,
				object:    provider_graph.AccountKey(so.GetOwnerAccountId()),
			})
		}
		if so.GetBlockStoreId() != "" {
			edges = append(edges, providerGraphEdge{
				subject:   soKey,
				predicate: provider_graph.PredicateBlockStore,
				object:    provider_graph.BlockStoreKey(so.GetBlockStoreId()),
			})
		}
	}

	// Sort edges deterministically by subject, predicate, and object.
	slices.SortFunc(edges, func(a, b providerGraphEdge) int {
		if c := strings.Compare(a.subject, b.subject); c != 0 {
			return c
		}
		if c := strings.Compare(a.predicate, b.predicate); c != 0 {
			return c
		}
		return strings.Compare(a.object, b.object)
	})
	return edges
}

// writeProviderGraph formats snap as JSON/YAML or human-readable tables.
func writeProviderGraph(w io.Writer, snap *provider_graph.Snapshot, outputFormat string) error {
	// Derive canonical edges once for both structured and text output.
	edges := buildProviderGraphEdges(snap)
	if outputFormat == "json" || outputFormat == "yaml" {
		data, err := marshalProviderGraphJSON(snap, edges)
		if err != nil {
			return err
		}
		if w == os.Stdout {
			return formatOutput(data, outputFormat)
		}
		_, err = w.Write(append(data, '\n'))
		return err
	}

	// Write the root provider fields.
	writeFields(w, [][2]string{
		{"Provider", snap.Provider.GetProviderId()},
		{"Kind", snap.Provider.GetKind()},
	})

	// Write tables for accounts, sessions, keypairs, Spaces, block stores, and edges.
	if len(snap.Accounts) > 0 {
		io.WriteString(w, "\nAccounts ("+strconv.Itoa(len(snap.Accounts))+")\n")
		rows := [][]string{{"ACCOUNT", "DISPLAY NAME", "PRIMARY PEER"}}
		for _, a := range snap.Accounts {
			rows = append(rows, []string{a.GetAccountId(), a.GetDisplayName(), a.GetPrimaryPeerId()})
		}
		writeTable(w, "  ", rows)
	}
	if len(snap.Sessions) > 0 {
		io.WriteString(w, "\nSessions ("+strconv.Itoa(len(snap.Sessions))+")\n")
		rows := [][]string{{"SESSION", "ACCOUNT"}}
		for _, s := range snap.Sessions {
			rows = append(rows, []string{s.GetPeerId(), s.GetAccountId()})
		}
		writeTable(w, "  ", rows)
	}
	if len(snap.Keypairs) > 0 {
		io.WriteString(w, "\nKeypairs ("+strconv.Itoa(len(snap.Keypairs))+")\n")
		rows := [][]string{{"PEER", "ACCOUNT", "LABEL"}}
		for _, kp := range snap.Keypairs {
			rows = append(rows, []string{kp.GetPeerId(), kp.GetAccountId(), kp.GetLabel()})
		}
		writeTable(w, "  ", rows)
	}
	if len(snap.SharedObjects) > 0 {
		io.WriteString(w, "\nSpaces ("+strconv.Itoa(len(snap.SharedObjects))+")\n")
		rows := [][]string{{"OBJECT", "OWNER", "BLOCK STORE", "BACKEND"}}
		for _, so := range snap.SharedObjects {
			rows = append(rows, []string{so.GetObjectId(), so.GetOwnerAccountId(), so.GetBlockStoreId(), so.GetStorageBackendId()})
		}
		writeTable(w, "  ", rows)
	}
	if len(snap.BlockStores) > 0 {
		io.WriteString(w, "\nBlockStores ("+strconv.Itoa(len(snap.BlockStores))+")\n")
		rows := [][]string{{"BLOCK STORE", "OWNER", "KIND", "BACKEND"}}
		for _, bs := range snap.BlockStores {
			rows = append(rows, []string{bs.GetBlockStoreId(), bs.GetOwnerAccountId(), bs.GetBackendKind(), bs.GetStorageBackendId()})
		}
		writeTable(w, "  ", rows)
	}
	if len(edges) > 0 {
		io.WriteString(w, "\nEdges ("+strconv.Itoa(len(edges))+")\n")
		rows := [][]string{{"SUBJECT", "PREDICATE", "OBJECT"}}
		for _, e := range edges {
			rows = append(rows, []string{e.subject, e.predicate, e.object})
		}
		writeTable(w, "  ", rows)
	}
	return nil
}

// marshalProviderGraphJSON serializes snap and its canonical edges to JSON.
func marshalProviderGraphJSON(snap *provider_graph.Snapshot, edges []providerGraphEdge) ([]byte, error) {
	// Initialize the root JSON object and write provider metadata.
	buf, ms := newMarshalBuf()
	ms.WriteObjectStart()
	var top bool
	ms.WriteMoreIf(&top)
	ms.WriteObjectField("provider")
	ms.WriteObjectStart()

	// Write the provider identifier and deployment kind fields.
	var pf bool
	ms.WriteMoreIf(&pf)
	ms.WriteObjectField("providerId")
	ms.WriteString(snap.Provider.GetProviderId())
	ms.WriteMoreIf(&pf)
	ms.WriteObjectField("kind")
	ms.WriteString(snap.Provider.GetKind())
	ms.WriteObjectEnd()

	// Write the projected accounts array.
	ms.WriteMoreIf(&top)
	ms.WriteObjectField("accounts")
	ms.WriteArrayStart()
	var af bool
	for _, a := range snap.Accounts {
		ms.WriteMoreIf(&af)
		ms.WriteObjectStart()
		var f bool
		ms.WriteMoreIf(&f)
		ms.WriteObjectField("accountId")
		ms.WriteString(a.GetAccountId())
		if a.GetDisplayName() != "" {
			ms.WriteMoreIf(&f)
			ms.WriteObjectField("displayName")
			ms.WriteString(a.GetDisplayName())
		}
		if a.GetPrimaryPeerId() != "" {
			ms.WriteMoreIf(&f)
			ms.WriteObjectField("primaryPeerId")
			ms.WriteString(a.GetPrimaryPeerId())
		}
		ms.WriteObjectEnd()
	}
	ms.WriteArrayEnd()

	// Write the projected sessions array.
	ms.WriteMoreIf(&top)
	ms.WriteObjectField("sessions")
	ms.WriteArrayStart()
	var sf bool
	for _, s := range snap.Sessions {
		ms.WriteMoreIf(&sf)
		ms.WriteObjectStart()
		var f bool
		ms.WriteMoreIf(&f)
		ms.WriteObjectField("sessionId")
		ms.WriteString(s.GetPeerId())
		ms.WriteMoreIf(&f)
		ms.WriteObjectField("accountId")
		ms.WriteString(s.GetAccountId())
		ms.WriteObjectEnd()
	}
	ms.WriteArrayEnd()

	// Write the projected SharedObjects array.
	ms.WriteMoreIf(&top)
	ms.WriteObjectField("sharedObjects")
	ms.WriteArrayStart()
	var of bool
	for _, so := range snap.SharedObjects {
		ms.WriteMoreIf(&of)
		ms.WriteObjectStart()
		var f bool
		ms.WriteMoreIf(&f)
		ms.WriteObjectField("objectId")
		ms.WriteString(so.GetObjectId())
		ms.WriteMoreIf(&f)
		ms.WriteObjectField("ownerAccountId")
		ms.WriteString(so.GetOwnerAccountId())
		ms.WriteMoreIf(&f)
		ms.WriteObjectField("blockStoreId")
		ms.WriteString(so.GetBlockStoreId())
		if so.GetStorageBackendId() != "" {
			ms.WriteMoreIf(&f)
			ms.WriteObjectField("storageBackendId")
			ms.WriteString(so.GetStorageBackendId())
		}
		ms.WriteObjectEnd()
	}
	ms.WriteArrayEnd()

	// Write the projected BlockStores array.
	ms.WriteMoreIf(&top)
	ms.WriteObjectField("blockStores")
	ms.WriteArrayStart()
	var bf bool
	for _, bs := range snap.BlockStores {
		ms.WriteMoreIf(&bf)
		ms.WriteObjectStart()
		var f bool
		ms.WriteMoreIf(&f)
		ms.WriteObjectField("blockStoreId")
		ms.WriteString(bs.GetBlockStoreId())
		ms.WriteMoreIf(&f)
		ms.WriteObjectField("ownerAccountId")
		ms.WriteString(bs.GetOwnerAccountId())
		ms.WriteMoreIf(&f)
		ms.WriteObjectField("backendKind")
		ms.WriteString(bs.GetBackendKind())
		if bs.GetStorageBackendId() != "" {
			ms.WriteMoreIf(&f)
			ms.WriteObjectField("storageBackendId")
			ms.WriteString(bs.GetStorageBackendId())
		}
		ms.WriteObjectEnd()
	}
	ms.WriteArrayEnd()

	// Write the canonical graph edges array and close the root object.
	ms.WriteMoreIf(&top)
	ms.WriteObjectField("edges")
	ms.WriteArrayStart()
	var ef bool
	for _, e := range edges {
		ms.WriteMoreIf(&ef)
		ms.WriteObjectStart()
		var f bool
		ms.WriteMoreIf(&f)
		ms.WriteObjectField("subject")
		ms.WriteString(e.subject)
		ms.WriteMoreIf(&f)
		ms.WriteObjectField("predicate")
		ms.WriteString(e.predicate)
		ms.WriteMoreIf(&f)
		ms.WriteObjectField("object")
		ms.WriteString(e.object)
		ms.WriteObjectEnd()
	}
	ms.WriteArrayEnd()
	ms.WriteObjectEnd()
	return buf.Bytes(), nil
}
