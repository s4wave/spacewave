//go:build !js

package spacewave_cli

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/manifoldco/promptui"
	"github.com/pkg/errors"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/db/world"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

const (
	// shareWait is how long sharing waits for the Device to start its node.
	shareWait = 30 * time.Second
	// paperNodeID is the node that shares a Device's printers and scanners.
	paperNodeID = "paper"
)

// requireSharing returns once the mounted Device shares its printers and
// scanners. This computer starts sharing when its person agrees or share is
// set. Another computer must agree for itself, so the error says what to run
// there.
func (k *paperKind) requireSharing(c *cli.Context, args *paperArgs, mount *objectMount, share bool) error {
	// Read the Device. Nothing is left to do when it already shares.
	device, err := followDevice(c.Context, mount, func(*s4wave_device.Device) bool { return true })
	if err != nil {
		return err
	}
	if device.FindSelectablePaper() != nil {
		return nil
	}

	// Only the person at a computer may share what is near it.
	name := deviceName(mount.ObjectKey, device)
	if !args.isLocal(mount.ObjectKey) {
		return errors.Errorf("%s does not share its printers and scanners: on %s, run 'spacewave %s find --space %s --share'",
			name, name, k.noun, args.spaceID)
	}
	if !share {
		if !isInteractiveTerminal() {
			return errors.Errorf("%s does not share its printers and scanners: pass --share to let everyone who can edit the Space use them", name)
		}
		_, _ = os.Stderr.WriteString(name + " does not share its printers and scanners yet.\n" +
			"Everyone who can edit this Space could then print and scan on them.\n")
		if _, err := (&promptui.Prompt{Label: "Share them", IsConfirm: true, Stdout: os.Stderr}).Run(); err != nil {
			return errors.Errorf("%s still shares nothing", name)
		}
	}

	// Allow the node on this computer, then place it in the Space.
	err = runDevicePolicyMutation(c, args.statePath, func(_ *sdkClient, policy *device_policy.DevicePolicy) error {
		if !policy.PermitsNodeType(s4wave_flowgraph.PaperNodeTypeID) {
			policy.NodeTypeId = append(policy.NodeTypeId, s4wave_flowgraph.PaperNodeTypeID)
		}
		if mount.ObjectKey == args.sessionKey && !policy.ServesSpace(args.spaceID) {
			setServedSpace(policy, args.spaceID, sessionIndex32(args.sessionIdx), args.session)
		}
		return nil
	})
	if err != nil {
		return err
	}
	graphKey, err := placePaperNode(c.Context, mount.Engine, mount.ObjectKey, device)
	if err != nil {
		return err
	}

	// Wait for the Device to start it.
	ctx, cancel := context.WithTimeout(c.Context, shareWait)
	defer cancel()
	_, err = followDevice(ctx, mount, func(d *s4wave_device.Device) bool { return d.FindSelectablePaper() != nil })
	if ctx.Err() != nil && c.Err() == nil {
		return errors.Errorf("%s has not started sharing: 'spacewave flowgraph show --space %s --flowgraph %s' says why",
			name, args.spaceID, graphKey)
	}
	return err
}

// placePaperNode places a paper node on the Device in a Flowgraph of its own,
// and returns that Flowgraph's key. It changes nothing when a paper node is
// already placed there.
func placePaperNode(ctx context.Context, engine world.Engine, deviceKey string, device *s4wave_device.Device) (string, error) {
	// Name the Flowgraph after the Device.
	graphKey, err := s4wave_flowgraph.FlowgraphObjectKey("paper-" + strings.TrimPrefix(deviceKey, "devices/"))
	if err != nil {
		return "", err
	}
	placed := graphKey
	err = world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		// Keep a paper node that someone placed by hand.
		placed = graphKey
		uses, err := s4wave_flowgraph.ReadObjectUses(ctx, ws, deviceKey)
		if err != nil {
			return err
		}
		for _, use := range uses {
			if !use.Placed {
				continue
			}
			graph, err := world.LookupObjectBody[s4wave_flowgraph.Flowgraph](ctx, ws, use.FlowgraphKey)
			if err != nil {
				return err
			}
			if graph.GetNodes()[use.NodeID].GetTypeId() == s4wave_flowgraph.PaperNodeTypeID {
				placed = use.FlowgraphKey
				return nil
			}
		}

		// Create the Flowgraph the first time, then place the node.
		obj, found, err := ws.GetObject(ctx, graphKey)
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		if !found {
			op := &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: graphKey, Name: "Printers & Scanners on " + deviceName(deviceKey, device)}
			if _, _, err := ws.ApplyWorldOp(ctx, op, ""); err != nil {
				return err
			}
		}
		_, err = s4wave_flowgraph.UpdateFlowgraph(ctx, ws, graphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{paperNodeID: {TypeId: s4wave_flowgraph.PaperNodeTypeID}},
			SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{
				paperNodeID: {Copies: []*s4wave_flowgraph.FlowgraphPlacement{{
					Kind: s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: deviceKey,
				}}},
			},
		})
		return err
	})
	return placed, err
}

// followDevice follows the mounted Device until done accepts its state, and
// returns that state.
func followDevice(ctx context.Context, mount *objectMount, done func(*s4wave_device.Device) bool) (*s4wave_device.Device, error) {
	// Each report carries the whole Device.
	watch, err := s4wave_device.NewSRPCDeviceResourceServiceClient(mount.TypedClient).
		WatchDeviceState(ctx, &s4wave_device.WatchDeviceStateRequest{})
	if err != nil {
		return nil, err
	}
	defer watch.Close()

	// Read reports until one fits.
	for {
		response, err := watch.Recv()
		if err != nil {
			return nil, err
		}
		if done(response.GetState()) {
			return response.GetState(), nil
		}
	}
}
