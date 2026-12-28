package main

import (
	"context"
	"os"
	"runtime"

	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/s4wave/spacewave/db/core"
	common "github.com/s4wave/spacewave/db/examples/common"
	node_controller "github.com/s4wave/spacewave/db/node/controller"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/sirupsen/logrus"
)

// Run executes the cross-platform example.
func Run(ctx context.Context, le *logrus.Entry) error {
	// Construct the core bus.
	b, sr, err := core.NewCoreBus(ctx, le)
	if err != nil {
		return err
	}

	// Add the platform-specific storage volume.
	verbose := false
	av, _, ref, err := common.AddStorageVolume(ctx, le, b, sr, verbose)
	if err != nil {
		return err
	}
	defer ref.Release()

	// Resolve the node controller.
	// Construct the node controller.
	dir := resolver.NewLoadControllerWithConfig(&node_controller.Config{})
	_, _, ncRef, err := loader.WaitExecControllerRunning(ctx, b, dir, nil)
	if err != nil {
		return err
	}
	defer ncRef.Release()
	le.Info("node controller resolved")

	// Run the block and Git demos on the resolved volume.
	le.Info("storage volume resolved")
	volCtr := av.(volume.Controller)

	// Exercise the Cayley graph demo on the resolved volume.
	if err := common.RunDemoCayley(ctx, le, b, volCtr); err != nil {
		return err
	}

	// Exercise the Git demo with a clone source the current platform can access.
	cloneURL := "../../"
	if runtime.GOOS == "js" {
		// clone from the proxy (see ./proxy)
		// The demo could clone from GitHub, but GitHub doesn't set
		// cross-origin headers.
		cloneURL = "http://localhost:5000/.git/"
	}
	if err := common.RunDemoGit(ctx, le, b, volCtr, cloneURL); err != nil {
		le.WithError(err).Error("git demo failed")
	}

	return nil
}

func main() {
	// Configure logging for the cross-platform storage demos.
	ctx := context.Background()
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	le := logrus.NewEntry(log)

	// Run the storage demos and report failures to the invoking process.
	if err := Run(ctx, le); err != nil {
		os.Stderr.WriteString(err.Error())
		os.Stderr.WriteString("\n")
		os.Exit(1)
	}
}
