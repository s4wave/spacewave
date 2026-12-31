//go:build !tinygo

package objecttypes

import (
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	forge_dashboard "github.com/s4wave/spacewave/core/forge/dashboard"
	volume_world "github.com/s4wave/spacewave/db/volume/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	forge_worker_runtime "github.com/s4wave/spacewave/forge/worker/runtime"
	s4wave_alarm "github.com/s4wave/spacewave/sdk/alarm"
	s4wave_appconnector "github.com/s4wave/spacewave/sdk/appconnector"
	s4wave_appconnector_world "github.com/s4wave/spacewave/sdk/appconnector/world"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_backup_world "github.com/s4wave/spacewave/sdk/backup/world"
	s4wave_camera "github.com/s4wave/spacewave/sdk/camera"
	s4wave_camera_world "github.com/s4wave/spacewave/sdk/camera/world"
	s4wave_canvas_world "github.com/s4wave/spacewave/sdk/canvas/world"
	spacewave_chat "github.com/s4wave/spacewave/sdk/chat"
	spacewave_chat_world "github.com/s4wave/spacewave/sdk/chat/world"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_device_world "github.com/s4wave/spacewave/sdk/device/world"
	s4wave_display "github.com/s4wave/spacewave/sdk/display"
	s4wave_display_world "github.com/s4wave/spacewave/sdk/display/world"
	s4wave_flowgraph_world "github.com/s4wave/spacewave/sdk/flowgraph/world"
	s4wave_forge_world "github.com/s4wave/spacewave/sdk/forge/world"
	s4wave_git_world "github.com/s4wave/spacewave/sdk/git/world"
	s4wave_kv_world "github.com/s4wave/spacewave/sdk/kv/world"
	s4wave_layout_world "github.com/s4wave/spacewave/sdk/layout/world"
	s4wave_paper "github.com/s4wave/spacewave/sdk/paper"
	s4wave_paper_world "github.com/s4wave/spacewave/sdk/paper/world"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	s4wave_sandbox_world "github.com/s4wave/spacewave/sdk/sandbox/world"
	s4wave_sshhost "github.com/s4wave/spacewave/sdk/sshhost"
	s4wave_sshhost_world "github.com/s4wave/spacewave/sdk/sshhost/world"
	s4wave_terminal "github.com/s4wave/spacewave/sdk/terminal"
	s4wave_terminal_world "github.com/s4wave/spacewave/sdk/terminal/world"
	s4wave_unixfs_world "github.com/s4wave/spacewave/sdk/unixfs/world"
	s4wave_vm "github.com/s4wave/spacewave/sdk/vm"
	s4wave_vm_world "github.com/s4wave/spacewave/sdk/vm/world"
	s4wave_volume_world "github.com/s4wave/spacewave/sdk/volume/world"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
)

// commonObjectTypes exposes built-in types in native and GoScript Spaces.
var commonObjectTypes = map[string]objecttype.ObjectType{
	bldr_manifest_world.ManifestTypeID:        objecttype.NewObjectType(bldr_manifest_world.ManifestTypeID, s4wave_forge_world.ForgeReadOnlyFactory),
	volume_world.ObjectTypeID:                 s4wave_volume_world.VolumeType,
	s4wave_layout_world.ObjectLayoutTypeID:    s4wave_layout_world.ObjectLayoutType,
	s4wave_unixfs_world.UnixFSTypeID:          s4wave_unixfs_world.UnixFSType,
	s4wave_git_world.GitRepoTypeID:            s4wave_git_world.GitRepoType,
	s4wave_canvas_world.CanvasTypeID:          s4wave_canvas_world.CanvasType,
	s4wave_flowgraph_world.FlowgraphTypeID:    s4wave_flowgraph_world.FlowgraphType,
	s4wave_flowgraph_world.FlowgraphRunTypeID: s4wave_flowgraph_world.FlowgraphRunType,
	s4wave_git_world.GitWorktreeTypeID:        s4wave_git_world.GitWorktreeType,
	s4wave_kv_world.KvStoreTypeID:             s4wave_kv_world.KvStoreType,
	forge_cluster.ClusterTypeID:               s4wave_forge_world.ClusterType,
	forge_job.JobTypeID:                       s4wave_forge_world.JobType,
	forge_task.TaskTypeID:                     s4wave_forge_world.TaskType,
	forge_pass.PassTypeID:                     s4wave_forge_world.PassType,
	forge_execution.ExecutionTypeID:           s4wave_forge_world.ExecutionType,
	forge_worker.WorkerTypeID:                 forge_worker_runtime.WorkerType,
	forge_dashboard.ForgeDashboardTypeID:      s4wave_forge_world.DashboardType,
	spacewave_chat.ChatChannelTypeID:          spacewave_chat_world.ChatChannelType,
	spacewave_chat.ChatMessageTypeID:          spacewave_chat_world.ChatMessageType,
	s4wave_device.DeviceTypeID:                s4wave_device_world.DeviceType,
	s4wave_device.ComputersDashboardTypeID:    s4wave_device_world.ComputersDashboardType,
	s4wave_terminal.TerminalTypeID:            s4wave_terminal_world.TerminalType,
	s4wave_camera.CameraTypeID:                s4wave_camera_world.CameraType,
	s4wave_paper.PrinterTypeID:                s4wave_paper_world.PrinterType,
	s4wave_paper.ScannerTypeID:                s4wave_paper_world.ScannerType,
	s4wave_paper.ConnectionTypeID:             s4wave_paper_world.ConnectionType,
	s4wave_display.DisplayTypeID:              s4wave_display_world.DisplayType,
	s4wave_sshhost.SshHostTypeID:              s4wave_sshhost_world.SshHostType,
	s4wave_appconnector.AppConnectorTypeID:    s4wave_appconnector_world.AppConnectorType,
	s4wave_appconnector.AppSnapshotTypeID:     s4wave_appconnector_world.AppSnapshotType,
	s4wave_vm.VmV86TypeID:                     s4wave_vm_world.VmV86Type,
	s4wave_vm.V86ImageTypeID:                  s4wave_vm_world.V86ImageType,
	s4wave_sandbox.SandboxTypeID:              s4wave_sandbox_world.SandboxType,
	s4wave_alarm.AlarmTypeID:                  objecttype.NewObjectType(s4wave_alarm.AlarmTypeID, s4wave_forge_world.ForgeReadOnlyFactory),
	s4wave_backup.MachineProfileTypeID:        s4wave_backup_world.MachineProfileType,
	s4wave_backup.BackupSnapshotTypeID:        s4wave_backup_world.BackupSnapshotType,
}
