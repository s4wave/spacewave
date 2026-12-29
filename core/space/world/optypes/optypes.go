package optypes

import (
	"context"
	"strings"

	"github.com/aperturerobotics/common/typeid"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_ops "github.com/s4wave/spacewave/core/space/world/ops"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/byteslice"
	"github.com/s4wave/spacewave/db/blocktype"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	"github.com/s4wave/spacewave/identity"
	s4wave_alarm "github.com/s4wave/spacewave/sdk/alarm"
	s4wave_appconnector "github.com/s4wave/spacewave/sdk/appconnector"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_canvas "github.com/s4wave/spacewave/sdk/canvas"
	s4wave_kv_world "github.com/s4wave/spacewave/sdk/kv/world"
	s4wave_layout_world "github.com/s4wave/spacewave/sdk/layout/world"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	s4wave_sshhost "github.com/s4wave/spacewave/sdk/sshhost"
	s4wave_vm "github.com/s4wave/spacewave/sdk/vm"
	s4wave_wizard "github.com/s4wave/spacewave/sdk/world/wizard"
)

// schemaRegistry owns the Space schema and the types an import adds to it.
//
// buildTypes adds the types whose packages differ between builds. Plugins
// resolve the operations and block types they own, such as SQL, themselves.
// A native program that hosts Git objects adds their types by importing
// core/space/world/optypes/git. A native program without that import links no
// Git code.
type schemaRegistry struct {
	// types resolves the Space world operation and block types.
	types world.Schema
}

// registry is the Space schema. It is built once at package start and only
// added to from a package init, so lookups read it without a lock.
var registry = &schemaRegistry{types: world.NewSchema(
	space_world_ops.Types,
	s4wave_kv_world.WorldTypes,
	s4wave_alarm.AlarmTypes,
	s4wave_appconnector.AppconnectorTypes,
	s4wave_backup.BackupTypes,
	s4wave_sandbox.SandboxTypes,
	s4wave_sshhost.SshhostTypes,
	s4wave_wizard.WizardTypes,
	space_world.WorldTypes,
	s4wave_layout_world.WorldTypes,
	unixfs_block.FstreeTypes,
	forge_execution.ExecutionTypes,
	forge_job.JobTypes,
	forge_pass.PassTypes,
	forge_target.TargetTypes,
	forge_task.TaskTypes,
	identity.IdentityTypes,
	bldr_manifest.ManifestTypes,
	s4wave_canvas.StorageTypes,
	kvtx_block.KvtxTypes,
	gitBlockTypes,
	[]typeid.Type{
		// The Python resource package publishes the Secret message, and no
		// Python package ships typeid.proto, so Secret declares its ID here.
		{ID: s4wave_secret.SecretTypeID, New: func() any { return new(s4wave_secret.Secret) }},
		// VM images resolve here because the CDN catalog Space that publishes
		// them is mounted without the WasiVM plugin.
		{ID: s4wave_vm.WasiVmImageTypeID, New: func() any { return new(s4wave_vm.WasiVmImage) }},
	},
	buildTypes,
)}

// Register adds types to the Space schema. Call it only from a package
// init function: lookups read the schema without a lock.
//
// Register panics if a type ID is already declared.
func Register(lists ...[]typeid.Type) {
	registry.add(lists...)
}

// add records the types of lists in the Space schema. The caller adds only
// from a package init, before any lookup reads the schema.
func (r *schemaRegistry) add(lists ...[]typeid.Type) {
	for id, ctor := range world.NewSchema(lists...) {
		if _, ok := r.types[id]; ok {
			panic("optypes: type id declared twice: " + id)
		}
		r.types[id] = ctor
	}
}

// LookupWorldOp looks up the available world operation types.
func LookupWorldOp(ctx context.Context, opTypeID string) (world.Operation, error) {
	return registry.types.LookupOp(ctx, opTypeID)
}

// LookupBlockType looks up the Space block types.
func LookupBlockType(ctx context.Context, typeID string) (blocktype.BlockType, error) {
	// SDK app bindings are JSON leaves and wizards share one state block, so
	// both resolve by prefix.
	switch {
	case strings.HasPrefix(typeID, "sync/app/"):
		return blocktype.New[byteslice.ByteSlice](typeID), nil
	case strings.HasPrefix(typeID, "wizard/"):
		return blocktype.New[s4wave_wizard.WizardState](typeID), nil
	}
	return registry.types.LookupBlockType(ctx, typeID)
}

// BlockConstructors returns the root block constructor of each Space type
// that constructs a block, by type ID.
func BlockConstructors(ctx context.Context) map[string]block.Ctor {
	// The schema also holds operations. Keep only types that construct blocks.
	constructors := make(map[string]block.Ctor, len(registry.types))
	for id := range registry.types {
		if typ, err := registry.types.LookupBlockType(ctx, id); err == nil && typ != nil {
			constructors[id] = typ.Constructor
		}
	}
	return constructors
}
