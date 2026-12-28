package s4wave_scene_capture

import (
	"bytes"
	"context"
	"path"
	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/aperturerobotics/controllerbus/controller/resolver/static"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	forge_lib_util_inputfs "github.com/s4wave/spacewave/forge/lib/util/inputfs"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	"github.com/sirupsen/logrus"
)

const (
	// ScanStepControllerID is the Forge controller ID of the native
	// capture-to-scan Step.
	ScanStepControllerID = "scene/capture/generate-scan"
	// NodeScan is the Step node ID in a single-step scan generation Flowgraph.
	NodeScan = "scan"
)

// ScanStepVersion is the version of the native capture-to-scan Step controller.
var ScanStepVersion = controller.MustParseVersion("0.0.1")

// ResolvedInputName returns InputName or InputCapture when unset.
func (c *GenerateScanConfig) ResolvedInputName() string {
	if name := c.GetInputName(); name != "" {
		return name
	}
	return InputCapture
}

// ResolvedSourcePath returns SourcePath or DefaultCaptureFile when unset.
func (c *GenerateScanConfig) ResolvedSourcePath() string {
	if p := c.GetSourcePath(); p != "" {
		return p
	}
	return DefaultCaptureFile
}

// ResolvedOutputName returns OutputName or OutputScene when unset.
func (c *GenerateScanConfig) ResolvedOutputName() string {
	if name := c.GetOutputName(); name != "" {
		return name
	}
	return OutputScene
}

// Validate checks that the input name, output name and relative capture path
// are valid.
func (c *GenerateScanConfig) Validate() error {
	// Validate Forge input and output port names.
	if err := forge_lib_util_inputfs.ValidateName(c.ResolvedInputName()); err != nil {
		return errors.Wrap(err, "input_name")
	}
	if err := forge_lib_util_inputfs.ValidateName(c.ResolvedOutputName()); err != nil {
		return errors.Wrap(err, "output_name")
	}

	// Require source_path to stay inside the input directory.
	src := c.ResolvedSourcePath()
	cleaned := path.Clean(src)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") {
		return errors.Errorf("source_path must be a relative path inside the input: %q", src)
	}
	return nil
}

// GetConfigID returns the unique controller configuration ID.
func (c *GenerateScanConfig) GetConfigID() string {
	return ScanStepControllerID
}

// EqualsConfig reports whether other holds an equal GenerateScanConfig.
func (c *GenerateScanConfig) EqualsConfig(other config.Config) bool {
	oc, ok := other.(*GenerateScanConfig)
	return ok && c.EqualVT(oc)
}

// ScanStepController turns a PLY capture stored in a UnixFS input tree into a
// loadable 3D Tiles Gaussian splat scan (tileset.json and tiles/0.glb) stored
// in its UnixFS output.
type ScanStepController struct {
	// le is the controller logger.
	le *logrus.Entry
	// bus is the controller bus.
	bus bus.Bus
	// conf is the Step configuration.
	conf *GenerateScanConfig
	// inputVals holds the resolved Forge Task inputs.
	inputVals forge_target.InputMap
	// handle accesses execution storage and publishes outputs.
	handle forge_target.ExecControllerHandle
}

// NewScanStepController builds one ScanStepController for conf.
func NewScanStepController(le *logrus.Entry, b bus.Bus, conf *GenerateScanConfig) *ScanStepController {
	return &ScanStepController{le: le, bus: b, conf: conf}
}

// GetControllerInfo describes the capture-to-scan Step controller.
func (c *ScanStepController) GetControllerInfo() *controller.Info {
	return controller.NewInfo(ScanStepControllerID, ScanStepVersion, "scene capture to 3D Tiles Gaussian splat scan Step")
}

// InitForgeExecController validates conf and stores the execution inputs and
// handle.
func (c *ScanStepController) InitForgeExecController(
	ctx context.Context,
	inputVals forge_target.InputMap,
	handle forge_target.ExecControllerHandle,
) error {
	c.inputVals = inputVals
	c.handle = handle
	return c.conf.Validate()
}

// Execute reads the capture file from the UnixFS input, builds the
// deterministic tileset.json and tiles/0.glb scan, stores them as a UnixFS
// directory tree, and publishes the output root.
func (c *ScanStepController) Execute(ctx context.Context) error {
	// Read the PLY capture bytes from the input UnixFS tree.
	captureData, err := c.readCapture(ctx)
	if err != nil {
		return err
	}

	// Build the 3D Tiles tileset and KHR_gaussian_splatting GLB outside storage locks.
	tilesetJSON, tileGLB, err := BuildScanFiles(captureData)
	if err != nil {
		return errors.Wrap(err, "build scan")
	}

	// Store the generated scan directory in the execution stage.
	root, err := c.storeScan(ctx, tilesetJSON, tileGLB)
	if err != nil {
		return errors.Wrap(err, "store scan")
	}

	// Publish the generated UnixFS directory root on the configured output.
	val := forge_value.NewValueWithBlockRef(c.conf.ResolvedOutputName(), root)
	return c.handle.SetOutputs(ctx, forge_value.ValueSlice{val}, true)
}

// readCapture opens the input UnixFS directory and reads the configured PLY
// capture file into memory up to maxCaptureBytes.
func (c *ScanStepController) readCapture(ctx context.Context) ([]byte, error) {
	// Resolve input coordinates and open the execution storage cursor.
	var data []byte
	inputName := c.conf.ResolvedInputName()
	sourcePath := c.conf.ResolvedSourcePath()
	err := c.handle.AccessStorage(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open the input UnixFS root and locate the capture file.
		rootHandle, err := forge_lib_util_inputfs.Open(ctx, cs, c.inputVals, inputName)
		if err != nil {
			return err
		}
		defer rootHandle.Release()
		fileHandle, _, err := rootHandle.LookupPath(ctx, sourcePath)
		if fileHandle != nil {
			defer fileHandle.Release()
		}
		if err != nil {
			return errors.Wrapf(err, "lookup %q in input %q", sourcePath, inputName)
		}

		// Require a non-empty regular file within the capture size bound.
		size, err := fileHandle.GetSize(ctx)
		if err != nil {
			return errors.Wrapf(err, "stat %q", sourcePath)
		}
		if size == 0 {
			return errors.Errorf("capture file %q is empty", sourcePath)
		}
		if size > maxCaptureBytes {
			return errors.Errorf("capture file %q is %d bytes, max %d", sourcePath, size, maxCaptureBytes)
		}

		// Read the entire capture file into memory.
		buf := make([]byte, int(size)) //nolint:gosec
		var offset int64
		for offset < int64(len(buf)) {
			n, readErr := fileHandle.ReadAt(ctx, offset, buf[offset:])
			if readErr != nil {
				return errors.Wrapf(readErr, "read %q at %d", sourcePath, offset)
			}
			if n <= 0 {
				return errors.Errorf("short read on %q at %d of %d", sourcePath, offset, len(buf))
			}
			offset += n
		}
		data = buf
		return nil
	})
	return data, err
}

// storeScan writes tileset.json and tiles/0.glb into a new UnixFS directory
// root inside the execution storage stage.
func (c *ScanStepController) storeScan(ctx context.Context, tilesetJSON, tileGLB []byte) (*block.BlockRef, error) {
	var root *block.BlockRef
	ts := c.handle.GetTimestamp()
	err := c.handle.AccessStorage(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Create the root UnixFS directory block and tree handle.
		btx, bcs := cs.BuildTransactionAtRef(nil, nil)
		rootNode := unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, ts)
		bcs.SetBlock(rootNode, true)
		fsTree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
		if err != nil {
			return err
		}

		// Write tileset.json at the root of the scan directory.
		tilesetNode, err := fsTree.Mknod(SceneFile, unixfs_block.NodeType_NodeType_FILE, nil, 0o644, ts)
		if err != nil {
			return err
		}
		if err := tilesetNode.InitFileWithReader(ctx, bytes.NewReader(tilesetJSON), nil); err != nil {
			return err
		}

		// Write tiles/0.glb beneath the tiles subdirectory.
		tilesDir, err := fsTree.Mknod("tiles", unixfs_block.NodeType_NodeType_DIRECTORY, nil, 0o755, ts)
		if err != nil {
			return err
		}
		tileNode, err := tilesDir.Mknod("0.glb", unixfs_block.NodeType_NodeType_FILE, nil, 0o644, ts)
		if err != nil {
			return err
		}
		if err := tileNode.InitFileWithReader(ctx, bytes.NewReader(tileGLB), nil); err != nil {
			return err
		}

		// Commit the UnixFS transaction and keep its root ref.
		root, _, err = btx.Write(ctx, true)
		return err
	})
	return root, err
}

// HandleDirective handles no directives.
func (c *ScanStepController) HandleDirective(ctx context.Context, inst directive.Instance) ([]directive.Resolver, error) {
	return nil, nil
}

// Close releases controller resources.
func (c *ScanStepController) Close() error {
	return nil
}

// NewScanStepFactory constructs the controller factory for ScanStepController.
func NewScanStepFactory(b bus.Bus) controller.Factory {
	return bus.NewBusFactory(
		b,
		ScanStepControllerID,
		ScanStepVersion,
		func() *GenerateScanConfig {
			return &GenerateScanConfig{}
		},
		func(le *logrus.Entry, b bus.Bus, cc *GenerateScanConfig) (controller.Controller, error) {
			return NewScanStepController(le, b, cc), nil
		},
	)
}

// AddFactories registers the native capture-to-scan Step factory on sr.
func AddFactories(b bus.Bus, sr *static.Resolver) {
	sr.AddFactory(NewScanStepFactory(b))
}

// GenerateScanGraph builds a Flowgraph update whose single capture-to-scan
// Step reads sourcePath from the UnixFS object at sourceKey and commits the
// resulting 3D Tiles Gaussian splat scan to the UnixFS object sink at scanKey.
// When deviceKey is non-empty, the Step is placed on that Device.
func GenerateScanGraph(sourceKey, sourcePath, scanKey, deviceKey string) (*s4wave_flowgraph.UpdateFlowgraphRequest, error) {
	// Validate object keys and encode the Step configuration.
	if sourceKey == "" {
		return nil, errors.New("source key is empty")
	}
	if scanKey == "" {
		return nil, errors.New("scan key is empty")
	}
	conf := &GenerateScanConfig{
		InputName:  InputCapture,
		SourcePath: sourcePath,
		OutputName: OutputScene,
	}
	if err := conf.Validate(); err != nil {
		return nil, err
	}
	confJSON, err := conf.MarshalJSON()
	if err != nil {
		return nil, err
	}

	// Build the Step node wired into the UnixFS splat object sink.
	stepNode := &s4wave_flowgraph.FlowgraphNode{
		TypeId: s4wave_flowgraph.StepNodeTypeID,
		StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{Target: &forge_target.Target{
			Inputs: []*forge_target.Input{{
				Name:        InputCapture,
				InputType:   forge_target.InputType_InputType_WORLD_OBJECT,
				WorldObject: &forge_target.InputWorldObject{ObjectKey: sourceKey},
			}},
			Outputs: []*forge_target.Output{{
				Name:       OutputScene,
				OutputType: forge_target.OutputType_OutputType_EXEC,
				ExecOutput: OutputScene,
			}},
			Exec: &forge_target.Exec{
				Controller: &configset_proto.ControllerConfig{
					Id:     ScanStepControllerID,
					Rev:    1,
					Config: confJSON,
				},
			},
		}}},
		Ports: []*s4wave_flowgraph.FlowgraphPort{
			port(OutputScene, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
		},
	}
	sinkNode := &s4wave_flowgraph.FlowgraphNode{
		TypeId:     s4wave_flowgraph.ObjectSinkNodeTypeID,
		ObjectKey:  scanKey,
		Parameters: map[string]string{s4wave_flowgraph.ObjectSinkTypeParameter: unixfs_world.FSNodeTypeID},
		Ports: []*s4wave_flowgraph.FlowgraphPort{
			port(sinkPort, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
		},
	}
	update := &s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			NodeScan:  stepNode,
			NodeSplat: sinkNode,
		},
		SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{
			NodeScan: connect(NodeScan, OutputScene, NodeSplat, sinkPort),
		},
	}
	if deviceKey != "" {
		update.SetPlacements = map[string]*s4wave_flowgraph.FlowgraphPlacements{
			NodeScan: {Copies: []*s4wave_flowgraph.FlowgraphPlacement{{
				Kind:      s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE,
				ObjectKey: deviceKey,
			}}},
		}
	}
	return update, nil
}

// _ is a type assertion
var (
	_ config.Config               = (*GenerateScanConfig)(nil)
	_ block.Block                 = (*GenerateScanConfig)(nil)
	_ forge_target.ExecController = (*ScanStepController)(nil)
)
