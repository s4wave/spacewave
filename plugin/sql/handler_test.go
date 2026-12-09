package sql_plugin

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	resource "github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	resource_objecttype_registry "github.com/s4wave/spacewave/core/resource/objecttype/registry"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	resource_worldop_registry "github.com/s4wave/spacewave/core/resource/worldop/registry"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	hydra_sql "github.com/s4wave/spacewave/db/sql"
	sql_mysql "github.com/s4wave/spacewave/db/sql/mysql"
	sql_rpc "github.com/s4wave/spacewave/db/sql/rpc"
	sql_rpc_client "github.com/s4wave/spacewave/db/sql/rpc/client"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_objecttype_registry "github.com/s4wave/spacewave/sdk/objecttype/registry"
	s4wave_quickstart_registry "github.com/s4wave/spacewave/sdk/quickstart/registry"
	s4wave_sql_query "github.com/s4wave/spacewave/sdk/sql/query"
	s4wave_sql_query_result "github.com/s4wave/spacewave/sdk/sql/query-result"
	s4wave_sql_query_result_world "github.com/s4wave/spacewave/sdk/sql/query-result/world"
	s4wave_sql_query_world "github.com/s4wave/spacewave/sdk/sql/query/world"
	s4wave_sql_schema_world "github.com/s4wave/spacewave/sdk/sql/schema/world"
	s4wave_sql_table_view_world "github.com/s4wave/spacewave/sdk/sql/table-view/world"
	s4wave_sql_workbench "github.com/s4wave/spacewave/sdk/sql/workbench"
	s4wave_sql_workbench_world "github.com/s4wave/spacewave/sdk/sql/workbench/world"
	s4wave_sql_world "github.com/s4wave/spacewave/sdk/sql/world"
	s4wave_viewer_registry "github.com/s4wave/spacewave/sdk/viewer/registry"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	s4wave_worldop_registry "github.com/s4wave/spacewave/sdk/worldop/registry"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// TestSQLSchemaOwnsSQLBlockTypes checks that the plugin schema constructs the
// SQL object roots and leaves other type IDs to other resolvers.
func TestSQLSchemaOwnsSQLBlockTypes(t *testing.T) {
	for _, tc := range []struct {
		typeID string
		want   block.Block
	}{
		{s4wave_sql_query.SqlQueryTypeID, (*s4wave_sql_query.Query)(nil)},
		{s4wave_sql_workbench.SqlWorkbenchTypeID, (*s4wave_sql_workbench.Workbench)(nil)},
		{s4wave_sql_world.SqlDbTypeID, (*sql_mysql.Root)(nil)},
		{"unknown/object", nil},
	} {
		// Resolve the block type, then check its identity and constructor.
		got, err := sqlSchema.LookupBlockType(t.Context(), tc.typeID)
		if err != nil {
			t.Fatalf("LookupBlockType(%s): %v", tc.typeID, err)
		}
		if tc.want == nil {
			if got != nil {
				t.Fatalf("LookupBlockType(%s) = %v, want nil", tc.typeID, got)
			}
			continue
		}
		if got == nil || got.GetBlockTypeID() != tc.typeID {
			t.Fatalf("LookupBlockType(%s) = %v, want its block type", tc.typeID, got)
		}
		if blk := got.Constructor(); reflect.TypeOf(blk) != reflect.TypeOf(tc.want) {
			t.Fatalf("LookupBlockType(%s) constructs %T, want %T", tc.typeID, blk, tc.want)
		}
	}
}

func TestSQLHandlerValidateOpUnmarshalsEverySQLOperation(t *testing.T) {
	rootRef := testSQLObjectRef(t)
	for _, tc := range []struct {
		name           string
		op             world.Operation
		wantInitialize bool
	}{
		{
			name: "sql db set root",
			op:   s4wave_sql_world.NewSqlSetRootOp("sql/db/test", nil, rootRef, nil),
		},
		{
			name: "query set root",
			op:   s4wave_sql_query_world.NewSqlQuerySetRootOp("sql/query/test", rootRef),
		},
		{
			name:           "query initialize root",
			op:             s4wave_sql_query_world.NewSqlQueryInitializeRootOp("sql/query/test", rootRef),
			wantInitialize: true,
		},
		{
			name: "query result set root",
			op:   s4wave_sql_query_result_world.NewSqlQueryResultSetRootOp("sql/query-result/test", rootRef),
		},
		{
			name: "schema set root",
			op:   s4wave_sql_schema_world.NewSqlSchemaSetRootOp("sql/schema/test", rootRef),
		},
		{
			name: "table view set root",
			op:   s4wave_sql_table_view_world.NewSqlTableViewSetRootOp("sql/table-view/test", rootRef),
		},
		{
			name: "workbench set root",
			op:   s4wave_sql_workbench_world.NewSqlWorkbenchSetRootOp("sql/workbench/test", rootRef),
		},
		{
			name:           "workbench initialize root",
			op:             s4wave_sql_workbench_world.NewSqlWorkbenchInitializeRootOp("sql/workbench/test", rootRef),
			wantInitialize: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Encode the SQL operation payload for validation.
			data, err := tc.op.MarshalVT()
			if err != nil {
				t.Fatalf("MarshalVT: %v", err)
			}

			// Validate the encoded SQL operation through the handler.
			h := s4wave_worldop_registry.NewHandler(nil, sqlSchema.LookupOp)
			resp, err := h.ValidateOp(context.Background(), &s4wave_worldop_registry.ValidateOpRequest{
				OperationTypeId: tc.op.TypeID(),
				OpData:          data,
			})
			if err != nil {
				t.Fatalf("ValidateOp returned RPC error: %v", err)
			}

			// Check that the handler accepts the SQL operation payload.
			if resp.GetError() != "" {
				t.Fatalf("ValidateOp(%s) error = %q, want empty", tc.op.TypeID(), resp.GetError())
			}

			// Decode the SQL operation for contract checks.
			decoded, err := sqlSchema.LookupOp(context.Background(), tc.op.TypeID())
			if err == nil {
				err = decoded.UnmarshalVT(data)
			}
			if err != nil {
				t.Fatalf("decode %s: %v", tc.op.TypeID(), err)
			}

			// Check the decoded operation identity and initialization mode.
			if decoded.TypeID() != tc.op.TypeID() {
				t.Fatalf("decoded op id = %q, want %q", decoded.TypeID(), tc.op.TypeID())
			}
			if err := world.ValidateOp(decoded); err != nil {
				t.Fatalf("decoded op Validate: %v", err)
			}
			switch op := decoded.(type) {
			case *s4wave_sql_query_world.SqlQuerySetRootOp:
				if op.GetInitializeOnly() != tc.wantInitialize {
					t.Fatalf("query initialize_only = %v, want %v", op.GetInitializeOnly(), tc.wantInitialize)
				}
			case *s4wave_sql_workbench_world.SqlWorkbenchSetRootOp:
				if op.GetInitializeOnly() != tc.wantInitialize {
					t.Fatalf("workbench initialize_only = %v, want %v", op.GetInitializeOnly(), tc.wantInitialize)
				}
			}
		})
	}
}

func TestSQLValidateOpReportsLookupUnmarshalAndValidationErrors(t *testing.T) {
	h := s4wave_worldop_registry.NewHandler(nil, sqlSchema.LookupOp)
	for _, tc := range []struct {
		name    string
		opID    string
		data    []byte
		wantErr string
	}{
		{
			name:    "unknown operation type",
			opID:    "sql/missing/set-root",
			wantErr: "operation type was not handled",
		},
		{
			name:    "invalid protobuf payload",
			opID:    s4wave_sql_world.SqlSetRootOpTypeID,
			data:    []byte{0xff},
			wantErr: "unexpected EOF",
		},
		{
			name:    "decoded op fails Validate",
			opID:    s4wave_sql_world.SqlSetRootOpTypeID,
			wantErr: "object key cannot be empty",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := h.ValidateOp(context.Background(), &s4wave_worldop_registry.ValidateOpRequest{
				OperationTypeId: tc.opID,
				OpData:          tc.data,
			})
			if err != nil {
				t.Fatalf("ValidateOp returned RPC error: %v", err)
			}
			if !strings.Contains(resp.GetError(), tc.wantErr) {
				t.Fatalf("ValidateOp error = %q, want substring %q", resp.GetError(), tc.wantErr)
			}
		})
	}
}

func TestRegisterSQLRejectsZeroResourceIDs(t *testing.T) {
	for _, tc := range []struct {
		name    string
		zeroAt  string
		wantErr string
	}{
		{
			name:    "object type registry",
			zeroAt:  "object",
			wantErr: "sql plugin: object type sql/db registration returned zero resource id",
		},
		{
			name:    "world op registry",
			zeroAt:  "worldop",
			wantErr: "sql plugin: world op sql/db/set-root registration returned zero resource id",
		},
		{
			name:    "quickstart registry",
			zeroAt:  "quickstart",
			wantErr: "sql plugin: quickstart sql registration returned zero resource id",
		},
		{
			name:    "viewer registry",
			zeroAt:  "viewer",
			wantErr: "sql plugin: viewer sql/db registration returned zero resource id",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Install the SQL viewer registration for this registry failure case.
			oldViewers := sqlViewerRegistrations
			sqlViewerRegistrations = []*s4wave_viewer_registry.ViewerRegistration{{
				TypeId:     s4wave_sql_world.SqlDbTypeID,
				ViewerName: "SQL DB",
				ScriptPath: "plugin/sql/viewer.tsx",
				Surface:    s4wave_viewer_registry.ViewerSurface_VIEWER_SURFACE_WEB,
			}}
			t.Cleanup(func() { sqlViewerRegistrations = oldViewers })

			// Connect the registry harness that returns a zero resource ID.
			fake := &zeroResourceRegistry{zeroAt: tc.zeroAt}
			client, rootClient, cleanup := newRegisterSQLHarness(t, fake)
			defer cleanup()

			// Try SQL registration and retain its partial references for cleanup.
			refs, err := registerSQL(context.Background(), client, rootClient)
			defer func() {
				for _, ref := range refs {
					ref.Release()
				}
			}()

			// Check that SQL registration reports the expected zero resource ID error.
			if err == nil {
				t.Fatal("registerSQL succeeded, want zero resource id error")
			}
			if err.Error() != tc.wantErr {
				t.Fatalf("registerSQL error = %q, want %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestSQLHandlerSeedSQLQuickstartFinishesPartialSeedAndKeepsEdits(t *testing.T) {
	// Start the World testbed for SQL quickstart seeding.
	ctx := context.Background()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Leave the database object an earlier run created before the run failed,
	// with an empty root and no type.
	created, err := tb.WorldState.CreateObject(ctx, sqlQuickstartDBKey, nil)
	world.ReleaseObjectState(created)
	if err != nil {
		t.Fatalf("create partial %s: %v", sqlQuickstartDBKey, err)
	}

	// Seed again: the run finishes the half-written database and the query.
	handler := &SQLHandler{
		le: logrus.NewEntry(logrus.New()),
		b:  tb.Bus,
	}
	if err := handler.seedSQLQuickstart(ctx, tb.WorldState); err != nil {
		t.Fatalf("seedSQLQuickstart after partial run: %v", err)
	}

	// Check the seeded database object type.
	if err := world_types.CheckObjectType(ctx, tb.WorldState, sqlQuickstartDBKey, s4wave_sql_world.SqlDbTypeID); err != nil {
		t.Fatalf("%s object type: %v", sqlQuickstartDBKey, err)
	}

	// Open the seeded SQL database and verify its quickstart schema.
	store, cleanupStore := openQuickstartSQLStore(t, ctx, handler, tb)
	defer cleanupStore()
	rootTx := openQuickstartSQLTx(t, ctx, store, false, "")
	defer rootTx.Discard()
	schemas := queryQuickstartStringColumn(t, ctx, rootTx, "SHOW DATABASES")
	if !containsString(schemas, "quickstart") {
		t.Fatalf("SHOW DATABASES = %v, want quickstart", schemas)
	}

	// Check the sample person stored in the quickstart database.
	row := queryQuickstartSingleRow(t, ctx, rootTx, "SELECT name, role FROM quickstart.people WHERE id = 1", []string{"name", "role"})
	if row[0] != "ada" || row[1] != "analyst" {
		t.Fatalf("quickstart.people id=1 = %v, want [ada analyst]", row)
	}

	// Check the sample project stored in the quickstart database.
	project := queryQuickstartSingleRow(t, ctx, rootTx, "SELECT title FROM quickstart.projects WHERE id = 10", []string{"title"})
	if project[0] != "difference engine notes" {
		t.Fatalf("quickstart.projects id=10 = %v, want [difference engine notes]", project)
	}

	// Open the seeded example query and check its target database.
	if err := world_types.CheckObjectType(ctx, tb.WorldState, sqlQuickstartQueryKey, s4wave_sql_query.SqlQueryTypeID); err != nil {
		t.Fatalf("%s object type: %v", sqlQuickstartQueryKey, err)
	}
	queryClient, cleanupQuery := openQuickstartQueryClient(t, ctx, handler, tb)
	defer cleanupQuery()
	query, err := queryClient.GetQueryText(ctx, &s4wave_sql_query.GetQueryTextRequest{})
	if err != nil {
		t.Fatalf("GetQueryText(%s): %v", sqlQuickstartQueryKey, err)
	}
	if got := query.GetTargetDbObjectKey(); got != sqlQuickstartDBKey {
		t.Fatalf("%s target db = %q, want %q", sqlQuickstartQueryKey, got, sqlQuickstartDBKey)
	}
	rootTx.Discard()

	// A person edits a sample row, then the seed runs again whole.
	editTx := openQuickstartSQLTx(t, ctx, store, true, "/quickstart")
	editOps, err := editTx.GetSqlOps(ctx)
	if err != nil {
		t.Fatalf("GetSqlOps: %v", err)
	}
	if _, err := editOps.ExecContext(ctx, "UPDATE people SET role = 'director' WHERE id = 1", nil); err != nil {
		t.Fatalf("edit quickstart.people: %v", err)
	}
	if err := editTx.Commit(ctx); err != nil {
		t.Fatalf("commit edit: %v", err)
	}
	if err := handler.seedSQLQuickstart(ctx, tb.WorldState); err != nil {
		t.Fatalf("seedSQLQuickstart after complete run: %v", err)
	}

	// The rerun kept the edit and wrote no second set of sample rows.
	rerunTx := openQuickstartSQLTx(t, ctx, store, false, "")
	defer rerunTx.Discard()
	row = queryQuickstartSingleRow(t, ctx, rerunTx, "SELECT role FROM quickstart.people WHERE id = 1", []string{"role"})
	if row[0] != "director" {
		t.Fatalf("quickstart.people id=1 role after rerun = %v, want [director]", row)
	}
	count := queryQuickstartSingleRow(t, ctx, rerunTx, "SELECT CAST(COUNT(*) AS CHAR) AS n FROM quickstart.people", []string{"n"})
	if count[0] != "2" {
		t.Fatalf("quickstart.people rows after rerun = %v, want [2]", count)
	}
}

func TestSQLObjectTypeBridgeAccessTypedObjectReadsQuickstartSchema(t *testing.T) {
	// Start the World testbed for SQL object type bridging.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Seed the SQL quickstart before opening its database through the bridge.
	handler := &SQLHandler{
		le: le,
		b:  tb.Bus,
	}
	if err := handler.seedSQLQuickstart(ctx, tb.WorldState); err != nil {
		t.Fatalf("seedSQLQuickstart: %v", err)
	}

	// Open the quickstart database through the SQL object type bridge.
	engineClient, typedObjects, cleanupBridge := newSQLObjectTypeBridgeHarness(
		t,
		ctx,
		le,
		handler,
		tb,
		s4wave_sql_world.SqlDbTypeID,
	)
	defer cleanupBridge()
	accessResp, err := typedObjects.AccessTypedObject(ctx, &s4wave_world.AccessTypedObjectRequest{
		ObjectKey: sqlQuickstartDBKey,
	})
	if err != nil {
		t.Fatalf("AccessTypedObject(%s): %v", sqlQuickstartDBKey, err)
	}
	if accessResp.GetTypeId() != s4wave_sql_world.SqlDbTypeID {
		t.Fatalf("AccessTypedObject(%s) type = %q, want %q", sqlQuickstartDBKey, accessResp.GetTypeId(), s4wave_sql_world.SqlDbTypeID)
	}

	// Attach the bridged SQL resource as a database store.
	sqlRef := engineClient.CreateResourceReference(accessResp.GetResourceId())
	defer sqlRef.Release()
	sqlClient, err := sqlRef.GetClient()
	if err != nil {
		t.Fatalf("SQL typed resource client: %v", err)
	}
	store := sql_rpc_client.NewStore(sql_rpc.NewSRPCSqlClient(sqlClient))
	tx := openQuickstartSQLTx(t, ctx, store, false, "")
	defer tx.Discard()

	// Check the quickstart schema through the bridged SQL store.
	schemas := queryQuickstartStringColumn(t, ctx, tx, "SHOW DATABASES")
	if !containsString(schemas, "quickstart") {
		t.Fatalf("SHOW DATABASES through bridged SQL resource = %v, want quickstart", schemas)
	}
}

func TestSQLObjectTypeBridgeInitializeEmptyQueryAndWorkbench(t *testing.T) {
	// Start the World testbed for empty SQL object initialization.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Seed the SQL database and create empty query and workbench objects.
	handler := &SQLHandler{le: le, b: tb.Bus}
	if err := handler.seedSQLQuickstart(ctx, tb.WorldState); err != nil {
		t.Fatalf("seedSQLQuickstart: %v", err)
	}
	queryKey := "sql/query/bridge-initialize"
	createEmptySQLTypedObject(t, ctx, tb.WorldState, queryKey, s4wave_sql_query.SqlQueryTypeID)
	workbenchKey := "sql/workbench/bridge-initialize"
	createEmptySQLTypedObject(t, ctx, tb.WorldState, workbenchKey, s4wave_sql_workbench.SqlWorkbenchTypeID)

	// Connect the object type bridge for query and workbench initialization.
	engineClient, typedObjects, cleanupBridge := newSQLObjectTypeBridgeHarness(
		t,
		ctx,
		le,
		handler,
		tb,
		s4wave_sql_query.SqlQueryTypeID,
		s4wave_sql_workbench.SqlWorkbenchTypeID,
	)
	defer cleanupBridge()

	// Open the empty query through the object type bridge.
	queryAccess, err := typedObjects.AccessTypedObject(ctx, &s4wave_world.AccessTypedObjectRequest{ObjectKey: queryKey})
	if err != nil {
		t.Fatalf("AccessTypedObject(%s): %v", queryKey, err)
	}
	queryRef := engineClient.CreateResourceReference(queryAccess.GetResourceId())
	defer queryRef.Release()
	querySRPC, err := queryRef.GetClient()
	if err != nil {
		t.Fatalf("query resource client: %v", err)
	}
	queryClient := s4wave_sql_query.NewSRPCSqlQueryResourceServiceClient(querySRPC)

	// Initialize the bridged query against the quickstart database.
	if _, err := queryClient.Initialize(ctx, &s4wave_sql_query.InitializeQueryRequest{
		SqlText:           "SELECT 1",
		DialectHint:       "mysql",
		TargetDbObjectKey: sqlQuickstartDBKey,
	}); err != nil {
		t.Fatalf("Initialize(%s): %v", queryKey, err)
	}

	// Check the initialized query text and database target.
	query, err := queryClient.GetQueryText(ctx, &s4wave_sql_query.GetQueryTextRequest{})
	if err != nil {
		t.Fatalf("GetQueryText(%s): %v", queryKey, err)
	}
	if query.GetSqlText() != "SELECT 1" || query.GetDialectHint() != "mysql" ||
		query.GetTargetDbObjectKey() != sqlQuickstartDBKey || len(query.GetParameters()) != 0 {
		t.Fatalf("bridged initialized query = %#v", query)
	}

	// Open the empty workbench through the object type bridge.
	workbenchAccess, err := typedObjects.AccessTypedObject(ctx, &s4wave_world.AccessTypedObjectRequest{ObjectKey: workbenchKey})
	if err != nil {
		t.Fatalf("AccessTypedObject(%s): %v", workbenchKey, err)
	}
	workbenchRef := engineClient.CreateResourceReference(workbenchAccess.GetResourceId())
	defer workbenchRef.Release()
	workbenchSRPC, err := workbenchRef.GetClient()
	if err != nil {
		t.Fatalf("workbench resource client: %v", err)
	}
	workbenchClient := s4wave_sql_workbench.NewSRPCSqlWorkbenchResourceServiceClient(workbenchSRPC)

	// Initialize the bridged workbench against the quickstart database.
	if _, err := workbenchClient.Initialize(ctx, &s4wave_sql_workbench.InitializeWorkbenchRequest{
		TargetDbObjectKey: sqlQuickstartDBKey,
		DisplayName:       "Bridge Workbench",
	}); err != nil {
		t.Fatalf("Initialize(%s): %v", workbenchKey, err)
	}

	// Check the initialized workbench state.
	workbenchResp, err := workbenchClient.GetWorkbench(ctx, &s4wave_sql_workbench.GetWorkbenchRequest{})
	if err != nil {
		t.Fatalf("GetWorkbench(%s): %v", workbenchKey, err)
	}
	workbench := workbenchResp.GetWorkbench()
	if workbench.GetTargetDbObjectKey() != sqlQuickstartDBKey || workbench.GetDisplayName() != "Bridge Workbench" ||
		len(workbench.GetPinnedQueryObjectKeys()) != 0 || len(workbench.GetOpenTabs()) != 0 ||
		workbench.GetLayout().SizeVT() != 0 || workbench.GetDescription() != "" {
		t.Fatalf("bridged initialized workbench = %#v", workbench)
	}
}

func createEmptySQLTypedObject(
	t *testing.T,
	ctx context.Context,
	ws world.WorldState,
	objectKey string,
	typeID string,
) {
	// Create the empty SQL object and assign its requested type.
	t.Helper()
	obj, err := ws.CreateObject(ctx, objectKey, &bucket.ObjectRef{})
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatalf("CreateObject(%s): %v", objectKey, err)
	}
	if err := world_types.SetObjectType(ctx, ws, objectKey, typeID); err != nil {
		t.Fatalf("SetObjectType(%s): %v", objectKey, err)
	}
}

func TestSQLObjectTypeBridgeRunQuickstartQueryServesResultGrid(t *testing.T) {
	// Start the World testbed for a bridged SQL query run.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Seed the SQL database and example query for execution.
	handler := &SQLHandler{
		le: le,
		b:  tb.Bus,
	}
	if err := handler.seedSQLQuickstart(ctx, tb.WorldState); err != nil {
		t.Fatalf("seedSQLQuickstart: %v", err)
	}

	// Connect the SQL object type bridge for database, query, and result resources.
	engineClient, typedObjects, cleanupBridge := newSQLObjectTypeBridgeHarness(
		t,
		ctx,
		le,
		handler,
		tb,
		s4wave_sql_world.SqlDbTypeID,
		s4wave_sql_query.SqlQueryTypeID,
		s4wave_sql_query_result.SqlQueryResultTypeID,
	)
	defer cleanupBridge()

	// Open the quickstart query through the object type bridge.
	queryAccess, err := typedObjects.AccessTypedObject(ctx, &s4wave_world.AccessTypedObjectRequest{
		ObjectKey: sqlQuickstartQueryKey,
	})
	if err != nil {
		t.Fatalf("AccessTypedObject(%s): %v", sqlQuickstartQueryKey, err)
	}
	if queryAccess.GetTypeId() != s4wave_sql_query.SqlQueryTypeID {
		t.Fatalf("AccessTypedObject(%s) type = %q, want %q", sqlQuickstartQueryKey, queryAccess.GetTypeId(), s4wave_sql_query.SqlQueryTypeID)
	}

	// Attach the bridged query resource client.
	queryRef := engineClient.CreateResourceReference(queryAccess.GetResourceId())
	defer queryRef.Release()
	querySRPC, err := queryRef.GetClient()
	if err != nil {
		t.Fatalf("SQL query typed resource client: %v", err)
	}
	queryClient := s4wave_sql_query.NewSRPCSqlQueryResourceServiceClient(querySRPC)

	// Run the quickstart query and require a result object key.
	runResp, err := queryClient.Run(ctx, &s4wave_sql_query.RunQueryRequest{MaxRows: 8})
	if err != nil {
		t.Fatalf("Run(%s): %v", sqlQuickstartQueryKey, err)
	}
	if runResp.GetError() != "" {
		t.Fatalf("Run(%s) returned SQL error: %s", sqlQuickstartQueryKey, runResp.GetError())
	}
	resultKey := runResp.GetResultObjectKey()
	if resultKey == "" {
		t.Fatal("Run returned empty result object key")
	}

	// Open the query result through the object type bridge.
	resultAccess, err := typedObjects.AccessTypedObject(ctx, &s4wave_world.AccessTypedObjectRequest{
		ObjectKey: resultKey,
	})
	if err != nil {
		t.Fatalf("AccessTypedObject(%s): %v", resultKey, err)
	}
	if resultAccess.GetTypeId() != s4wave_sql_query_result.SqlQueryResultTypeID {
		t.Fatalf("AccessTypedObject(%s) type = %q, want %q", resultKey, resultAccess.GetTypeId(), s4wave_sql_query_result.SqlQueryResultTypeID)
	}

	// Attach the bridged query result resource client.
	resultRef := engineClient.CreateResourceReference(resultAccess.GetResourceId())
	defer resultRef.Release()
	resultSRPC, err := resultRef.GetClient()
	if err != nil {
		t.Fatalf("SQL query result typed resource client: %v", err)
	}
	resultClient := s4wave_sql_query_result.NewSRPCSqlQueryResultResourceServiceClient(resultSRPC)

	// Read the result grid from the bridged query result.
	grid, err := resultClient.GetResultGrid(ctx, &s4wave_sql_query_result.GetResultGridRequest{})
	if err != nil {
		t.Fatalf("GetResultGrid(%s): %v", resultKey, err)
	}

	// Check the result grid source, database, rows, and columns.
	if grid.GetError().SizeVT() != 0 {
		t.Fatalf("GetResultGrid(%s) returned SQL error: %s", resultKey, grid.GetError().GetMessage())
	}
	if grid.GetSourceQueryObjectKey() != sqlQuickstartQueryKey {
		t.Fatalf("source query key = %q, want %q", grid.GetSourceQueryObjectKey(), sqlQuickstartQueryKey)
	}
	if grid.GetTargetDbObjectKey() != sqlQuickstartDBKey {
		t.Fatalf("target db key = %q, want %q", grid.GetTargetDbObjectKey(), sqlQuickstartDBKey)
	}
	if grid.GetRowCount() != 1 {
		t.Fatalf("row count = %d, want 1", grid.GetRowCount())
	}
	if got := len(grid.GetColumns()); got != 2 {
		t.Fatalf("columns = %d, want 2", got)
	}
	if grid.GetColumns()[0].GetName() != "name" || grid.GetColumns()[1].GetName() != "role" {
		t.Fatalf("columns = [%s %s], want [name role]", grid.GetColumns()[0].GetName(), grid.GetColumns()[1].GetName())
	}

	// Check the sample person returned in the result grid.
	row := singleQuickstartResultRow(t, grid.GetRowBatches(), 2)
	if row[0] != "ada" || row[1] != "analyst" {
		t.Fatalf("result row = %v, want [ada analyst]", row)
	}
}

func openQuickstartSQLStore(
	t *testing.T,
	ctx context.Context,
	handler *SQLHandler,
	tb *testbed.Testbed,
) (hydra_sql.SqlStore, func()) {
	// Open the quickstart SQL object as a database store client.
	t.Helper()
	inv, cleanup, err := handler.openObjectType(
		ctx,
		s4wave_sql_world.SqlDbTypeID,
		tb.Engine,
		tb.WorldState,
		sqlQuickstartDBKey,
	)
	if err != nil {
		t.Fatalf("openObjectType(%s): %v", sqlQuickstartDBKey, err)
	}
	store := sql_rpc_client.NewStore(sql_rpc.NewSRPCSqlClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(inv)))))
	return store, cleanup
}

func openQuickstartQueryClient(
	t *testing.T,
	ctx context.Context,
	handler *SQLHandler,
	tb *testbed.Testbed,
) (s4wave_sql_query.SRPCSqlQueryResourceServiceClient, func()) {
	// Open the quickstart query object as a query resource client.
	t.Helper()
	inv, cleanup, err := handler.openObjectType(
		ctx,
		s4wave_sql_query.SqlQueryTypeID,
		tb.Engine,
		tb.WorldState,
		sqlQuickstartQueryKey,
	)
	if err != nil {
		t.Fatalf("openObjectType(%s): %v", sqlQuickstartQueryKey, err)
	}
	client := s4wave_sql_query.NewSRPCSqlQueryResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(inv))))
	return client, cleanup
}

func newSQLObjectTypeBridgeHarness(
	t *testing.T,
	ctx context.Context,
	le *logrus.Entry,
	handler *SQLHandler,
	tb *testbed.Testbed,
	typeIDs ...string,
) (*resource_client.Client, s4wave_world.SRPCTypedObjectResourceServiceClient, func()) {
	// Retain bridge harness resources for release in reverse order.
	t.Helper()
	var cleanupFns []func()
	cleanup := func() {
		for _, cleanupFn := range slices.Backward(cleanupFns) {
			cleanupFn()
		}
	}

	// Register the requested SQL object types and retain their resource references.
	registry := resource_objecttype_registry.NewObjectTypeRegistryResource(nil)
	registryClient, registryRootClient, cleanupRegistry := newSQLResourceClient(t, registry.GetMux())
	cleanupFns = append(cleanupFns, cleanupRegistry)
	otRegistry := s4wave_objecttype_registry.NewSRPCObjectTypeRegistryResourceServiceClient(registryRootClient)
	for _, typeID := range typeIDs {
		regResp, err := otRegistry.RegisterObjectType(ctx, &s4wave_objecttype_registry.RegisterObjectTypeRequest{
			TypeId:   typeID,
			PluginId: PluginID,
		})
		if err != nil {
			cleanup()
			t.Fatalf("RegisterObjectType(%s): %v", typeID, err)
		}
		if regResp.GetResourceId() == 0 {
			cleanup()
			t.Fatalf("RegisterObjectType(%s) returned zero resource id", typeID)
		}
		regRef := registryClient.CreateResourceReference(regResp.GetResourceId())
		cleanupFns = append(cleanupFns, regRef.Release)
	}

	// Register SQL initialization operations and retain their resource references.
	worldOpRegistry := resource_worldop_registry.NewWorldOpRegistryResource(nil)
	worldOpRegistryClient, worldOpRegistryRootClient, cleanupWorldOpRegistry := newSQLResourceClient(t, worldOpRegistry.GetMux())
	cleanupFns = append(cleanupFns, cleanupWorldOpRegistry)
	worldOpRegistryService := s4wave_worldop_registry.NewSRPCWorldOpRegistryResourceServiceClient(worldOpRegistryRootClient)
	for _, opID := range []string{
		s4wave_sql_query_world.SqlQuerySetRootOpTypeID,
		s4wave_sql_workbench_world.SqlWorkbenchSetRootOpTypeID,
	} {
		regResp, err := worldOpRegistryService.RegisterWorldOp(ctx, &s4wave_worldop_registry.RegisterWorldOpRequest{
			OperationTypeId: opID,
			PluginId:        PluginID,
		})
		if err != nil {
			cleanup()
			t.Fatalf("RegisterWorldOp(%s): %v", opID, err)
		}
		if regResp.GetResourceId() == 0 {
			cleanup()
			t.Fatalf("RegisterWorldOp(%s) returned zero resource id", opID)
		}
		regRef := worldOpRegistryClient.CreateResourceReference(regResp.GetResourceId())
		cleanupFns = append(cleanupFns, regRef.Release)
	}

	// Attach the SQL plugin client to the controller bus.
	pluginClient := newSQLPluginClient(t, handler)
	pluginRel, err := tb.Bus.AddController(ctx, &sqlPluginLoadTestController{client: pluginClient}, nil)
	if err != nil {
		cleanup()
		t.Fatalf("AddController(plugin load): %v", err)
	}
	cleanupFns = append(cleanupFns, pluginRel)

	// Attach the SQL object type bridge to the controller bus.
	bridgeRel, err := tb.Bus.AddController(ctx, resource_objecttype_registry.NewBridgeController(le, tb.Bus, registry), nil)
	if err != nil {
		cleanup()
		t.Fatalf("AddController(object type bridge): %v", err)
	}
	cleanupFns = append(cleanupFns, bridgeRel)

	// Attach the SQL world operation bridge to the controller bus.
	worldOpBridgeRel, err := tb.Bus.AddController(
		ctx,
		resource_worldop_registry.NewWorldOpRegistryBridgeController(le, tb.Bus, worldOpRegistry),
		nil,
	)
	if err != nil {
		cleanup()
		t.Fatalf("AddController(world op bridge): %v", err)
	}
	cleanupFns = append(cleanupFns, worldOpBridgeRel)

	// Expose the World Engine through a typed object resource client.
	engineResource := resource_world.NewMount(le, tb.Bus, nil).NewEngineResource(tb.Engine, nil)
	engineClient, engineRootClient, cleanupEngine := newSQLResourceClient(t, engineResource.GetMux())
	cleanupFns = append(cleanupFns, cleanupEngine)
	typedObjects := s4wave_world.NewSRPCTypedObjectResourceServiceClient(engineRootClient)
	return engineClient, typedObjects, cleanup
}

func newSQLPluginClient(t *testing.T, handler *SQLHandler) srpc.Client {
	// Register SQL object type and world operation handlers in the plugin mux.
	t.Helper()
	rootMux := srpc.NewMux()
	if err := s4wave_objecttype_registry.SRPCRegisterObjectTypeHandlerService(rootMux, handler); err != nil {
		t.Fatalf("register SQL object type handler: %v", err)
	}
	if err := s4wave_worldop_registry.SRPCRegisterWorldOpHandlerService(rootMux, s4wave_worldop_registry.NewHandler(handler.le, sqlSchema.LookupOp)); err != nil {
		t.Fatalf("register SQL world op handler: %v", err)
	}

	// Expose the SQL plugin mux through the resource server.
	serverMux := srpc.NewMux()
	if err := resource_server.NewResourceServer(rootMux, "").Register(serverMux); err != nil {
		t.Fatalf("register SQL plugin resource server: %v", err)
	}
	return srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(serverMux)))
}

func newSQLResourceClient(t *testing.T, root srpc.Invoker) (*resource_client.Client, srpc.Client, func()) {
	// Connect a resource client to the supplied root mux.
	t.Helper()
	serverMux := srpc.NewMux()
	if err := resource_server.NewResourceServer(root, "").Register(serverMux); err != nil {
		t.Fatalf("register resource server: %v", err)
	}
	service := resource.NewSRPCResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(serverMux))))
	client, err := resource_client.NewClient(t.Context(), service)
	if err != nil {
		t.Fatalf("new resource client: %v", err)
	}

	// Access the root resource and transfer its cleanup to the caller.
	rootRef := client.AccessRootResource()
	rootClient, err := rootRef.GetClient()
	if err != nil {
		rootRef.Release()
		client.Release()
		t.Fatalf("root resource client: %v", err)
	}
	return client, rootClient, func() {
		rootRef.Release()
		client.Release()
	}
}

func openQuickstartSQLTx(
	t *testing.T,
	ctx context.Context,
	store hydra_sql.SqlStore,
	write bool,
	dsn string,
) hydra_sql.SqlTransaction {
	t.Helper()
	tx, err := store.NewSqlTransaction(ctx, write, dsn)
	if err != nil {
		t.Fatalf("NewSqlTransaction(write=%v, dsn=%q): %v", write, dsn, err)
	}
	return tx
}

func queryQuickstartStringColumn(t *testing.T, ctx context.Context, tx hydra_sql.SqlTransaction, query string) []string {
	// Read the SQL query rows and require a single result column.
	t.Helper()
	rows := queryQuickstartRows(t, ctx, tx, query)
	defer rows.Close()
	if cols := rows.Columns(); len(cols) != 1 {
		t.Fatalf("%s columns = %v, want one column", query, cols)
	}

	// Collect the SQL result column as strings until the rows end.
	var values []string
	for {
		dest := make([]driver.Value, 1)
		if err := rows.Next(dest); err != nil {
			if errors.Is(err, io.EOF) {
				return values
			}
			t.Fatalf("%s next: %v", query, err)
		}
		values = append(values, quickstartDriverString(t, query, dest[0]))
	}
}

func queryQuickstartSingleRow(
	t *testing.T,
	ctx context.Context,
	tx hydra_sql.SqlTransaction,
	query string,
	wantColumns []string,
) []string {
	// Read the SQL query rows and verify their columns.
	t.Helper()
	rows := queryQuickstartRows(t, ctx, tx, query)
	defer rows.Close()
	if got := rows.Columns(); !equalStringSlices(got, wantColumns) {
		t.Fatalf("%s columns = %v, want %v", query, got, wantColumns)
	}

	// Require exactly one row from the SQL query.
	dest := make([]driver.Value, len(wantColumns))
	if err := rows.Next(dest); err != nil {
		t.Fatalf("%s first row: %v", query, err)
	}
	if err := rows.Next(make([]driver.Value, len(wantColumns))); !errors.Is(err, io.EOF) {
		t.Fatalf("%s second row = %v, want EOF", query, err)
	}

	// Convert the SQL row values to strings.
	got := make([]string, len(dest))
	for idx, value := range dest {
		got[idx] = quickstartDriverString(t, query, value)
	}
	return got
}

func queryQuickstartRows(t *testing.T, ctx context.Context, tx hydra_sql.SqlTransaction, query string) driver.Rows {
	// Execute the SQL query through the transaction operations.
	t.Helper()
	ops, err := tx.GetSqlOps(ctx)
	if err != nil {
		t.Fatalf("GetSqlOps: %v", err)
	}
	rows, err := ops.QueryContext(ctx, query, nil)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return rows
}

func quickstartDriverString(t *testing.T, query string, value driver.Value) string {
	t.Helper()
	switch typed := value.(type) {
	case string:
		return typed
	case []byte:
		return string(typed)
	default:
		t.Fatalf("%s value = %#v, want string", query, value)
	}
	return ""
}

func singleQuickstartResultRow(t *testing.T, batches []*hydra_sql.RowBatch, wantValues int) []string {
	// Require a single SQL result row with the expected value count.
	t.Helper()
	if len(batches) != 1 {
		t.Fatalf("row batches = %d, want 1", len(batches))
	}
	rows := batches[0].GetRows()
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	values := rows[0].GetValues()
	if len(values) != wantValues {
		t.Fatalf("values = %d, want %d", len(values), wantValues)
	}

	// Convert the SQL result row values to strings.
	got := make([]string, len(values))
	for idx, value := range values {
		got[idx] = quickstartSQLValueString(t, value)
	}
	return got
}

func quickstartSQLValueString(t *testing.T, value *hydra_sql.SqlValue) string {
	t.Helper()
	switch typed := value.GetValue().(type) {
	case *hydra_sql.SqlValue_StrValue:
		return typed.StrValue
	case *hydra_sql.SqlValue_BlobValue:
		return string(typed.BlobValue)
	default:
		t.Fatalf("value = %#v, want string/blob", value)
	}
	return ""
}

func containsString(values []string, want string) bool {
	return slices.Contains(values, want)
}

func equalStringSlices(a []string, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for idx := range a {
		if a[idx] != b[idx] {
			return false
		}
	}
	return true
}

func testSQLObjectRef(t *testing.T) *bucket.ObjectRef {
	t.Helper()
	ref, err := block.BuildBlockRef([]byte("sql plugin test root"), nil)
	if err != nil {
		t.Fatalf("BuildBlockRef: %v", err)
	}
	return &bucket.ObjectRef{RootRef: ref}
}

func newRegisterSQLHarness(t *testing.T, fake *zeroResourceRegistry) (*resource_client.Client, srpc.Client, func()) {
	// Register the fake SQL registries in the harness root mux.
	t.Helper()
	rootMux := srpc.NewMux()
	if err := s4wave_objecttype_registry.SRPCRegisterObjectTypeRegistryResourceService(rootMux, fake); err != nil {
		t.Fatalf("register object type registry: %v", err)
	}
	if err := s4wave_worldop_registry.SRPCRegisterWorldOpRegistryResourceService(rootMux, fake); err != nil {
		t.Fatalf("register world op registry: %v", err)
	}
	if err := s4wave_quickstart_registry.SRPCRegisterQuickstartRegistryResourceService(rootMux, fake); err != nil {
		t.Fatalf("register quickstart registry: %v", err)
	}
	if err := s4wave_viewer_registry.SRPCRegisterViewerRegistryResourceService(rootMux, fake); err != nil {
		t.Fatalf("register viewer registry: %v", err)
	}

	// Connect a resource client to the fake registry server.
	serverMux := srpc.NewMux()
	if err := resource_server.NewResourceServer(rootMux, "").Register(serverMux); err != nil {
		t.Fatalf("register resource server: %v", err)
	}
	service := resource.NewSRPCResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(serverMux))))
	client, err := resource_client.NewClient(t.Context(), service)
	if err != nil {
		t.Fatalf("new resource client: %v", err)
	}

	// Access the fake registry root and transfer cleanup to the caller.
	rootRef := client.AccessRootResource()
	rootClient, err := rootRef.GetClient()
	if err != nil {
		rootRef.Release()
		client.Release()
		t.Fatalf("root resource client: %v", err)
	}
	return client, rootClient, func() {
		rootRef.Release()
		client.Release()
	}
}

type sqlPluginLoadTestController struct {
	client srpc.Client
}

func (*sqlPluginLoadTestController) GetControllerInfo() *controller.Info {
	return controller.NewInfo("plugin/sql/test-load", controller.MustParseVersion("0.0.1"), "SQL plugin test loader")
}

func (*sqlPluginLoadTestController) Execute(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

func (c *sqlPluginLoadTestController) HandleDirective(_ context.Context, inst directive.Instance) ([]directive.Resolver, error) {
	dir, ok := inst.GetDirective().(bldr_plugin.LoadPlugin)
	if !ok || dir.LoadPluginID() != PluginID {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]bldr_plugin.LoadPluginValue{bldr_plugin.NewRunningPlugin(c.client)}), nil)
}

func (*sqlPluginLoadTestController) Close() error {
	return nil
}

type zeroResourceRegistry struct {
	zeroAt string
}

func (r *zeroResourceRegistry) registrationResourceID(ctx context.Context, kind string) (uint32, error) {
	if r.zeroAt == kind {
		return 0, nil
	}
	client, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return 0, err
	}
	return client.AddResource(srpc.NewMux(), func() {})
}

func (r *zeroResourceRegistry) RegisterObjectType(
	ctx context.Context,
	_ *s4wave_objecttype_registry.RegisterObjectTypeRequest,
) (*s4wave_objecttype_registry.RegisterObjectTypeResponse, error) {
	resourceID, err := r.registrationResourceID(ctx, "object")
	if err != nil {
		return nil, err
	}
	return &s4wave_objecttype_registry.RegisterObjectTypeResponse{ResourceId: resourceID}, nil
}

func (*zeroResourceRegistry) WatchObjectTypes(
	*s4wave_objecttype_registry.WatchObjectTypesRequest,
	s4wave_objecttype_registry.SRPCObjectTypeRegistryResourceService_WatchObjectTypesStream,
) error {
	return errors.New("unexpected WatchObjectTypes")
}

func (r *zeroResourceRegistry) RegisterWorldOp(
	ctx context.Context,
	_ *s4wave_worldop_registry.RegisterWorldOpRequest,
) (*s4wave_worldop_registry.RegisterWorldOpResponse, error) {
	resourceID, err := r.registrationResourceID(ctx, "worldop")
	if err != nil {
		return nil, err
	}
	return &s4wave_worldop_registry.RegisterWorldOpResponse{ResourceId: resourceID}, nil
}

func (*zeroResourceRegistry) WatchWorldOps(
	*s4wave_worldop_registry.WatchWorldOpsRequest,
	s4wave_worldop_registry.SRPCWorldOpRegistryResourceService_WatchWorldOpsStream,
) error {
	return errors.New("unexpected WatchWorldOps")
}

func (r *zeroResourceRegistry) RegisterQuickstart(
	ctx context.Context,
	_ *s4wave_quickstart_registry.RegisterQuickstartRequest,
) (*s4wave_quickstart_registry.RegisterQuickstartResponse, error) {
	resourceID, err := r.registrationResourceID(ctx, "quickstart")
	if err != nil {
		return nil, err
	}
	return &s4wave_quickstart_registry.RegisterQuickstartResponse{ResourceId: resourceID}, nil
}

func (*zeroResourceRegistry) ListQuickstarts(
	context.Context,
	*s4wave_quickstart_registry.ListQuickstartsRequest,
) (*s4wave_quickstart_registry.ListQuickstartsResponse, error) {
	return nil, errors.New("unexpected ListQuickstarts")
}

func (*zeroResourceRegistry) WatchQuickstarts(
	*s4wave_quickstart_registry.WatchQuickstartsRequest,
	s4wave_quickstart_registry.SRPCQuickstartRegistryResourceService_WatchQuickstartsStream,
) error {
	return errors.New("unexpected WatchQuickstarts")
}

func (*zeroResourceRegistry) ExecuteQuickstart(
	context.Context,
	*s4wave_quickstart_registry.ExecuteQuickstartRequest,
) (*s4wave_quickstart_registry.ExecuteQuickstartResponse, error) {
	return nil, errors.New("unexpected ExecuteQuickstart")
}

func (r *zeroResourceRegistry) RegisterViewer(
	ctx context.Context,
	_ *s4wave_viewer_registry.RegisterViewerRequest,
) (*s4wave_viewer_registry.RegisterViewerResponse, error) {
	resourceID, err := r.registrationResourceID(ctx, "viewer")
	if err != nil {
		return nil, err
	}
	return &s4wave_viewer_registry.RegisterViewerResponse{ResourceId: resourceID}, nil
}

func (*zeroResourceRegistry) ListViewers(
	context.Context,
	*s4wave_viewer_registry.ListViewersRequest,
) (*s4wave_viewer_registry.ListViewersResponse, error) {
	return nil, errors.New("unexpected ListViewers")
}

func (*zeroResourceRegistry) WatchViewers(
	*s4wave_viewer_registry.WatchViewersRequest,
	s4wave_viewer_registry.SRPCViewerRegistryResourceService_WatchViewersStream,
) error {
	return errors.New("unexpected WatchViewers")
}
