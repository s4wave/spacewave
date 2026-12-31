//go:build !js

package spacewave_cli

import (
	"cmp"
	"context"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/paper"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_paper "github.com/s4wave/spacewave/sdk/paper"
	sdk_engine "github.com/s4wave/spacewave/sdk/world/engine"
)

// pathWait is how long a list waits for Devices to describe a machine.
const pathWait = 5 * time.Second

// paperArgs are the flags every printer and scanner command takes.
type paperArgs struct {
	// statePath is the daemon state directory.
	statePath string
	// sessionIdx is the daemon session index.
	sessionIdx uint
	// spaceID is the Space ID or name.
	spaceID string
}

// flags returns the flags followed by more.
func (a *paperArgs) flags(more ...cli.Flag) []cli.Flag {
	return append(append(clientFlags(&a.statePath, &a.sessionIdx), &cli.StringFlag{
		Name: "space", Aliases: []string{"space-id"}, EnvVars: []string{"SPACEWAVE_SPACE"},
		Usage: "Space ID or name (default: the only Space)", Destination: &a.spaceID,
	}), more...)
}

// mount mounts the object whose key resolve returns.
func (a *paperArgs) mount(c *cli.Context, resolve func(context.Context, *sdk_engine.SDKEngine) (string, error)) (*objectMount, error) {
	return mountObjectChain(c, a.statePath, fsURI{sessionIdx: sessionIndex32(a.sessionIdx), spaceID: a.spaceID}, resolve)
}

// paperKind is what the commands of printers and scanners differ in.
type paperKind struct {
	// noun names one machine, such as "printer".
	noun string
	// typeID is the object type.
	typeID string
	// readName reads the name of the object at a key.
	readName func(ctx context.Context, ws world.WorldState, key string) (string, error)
	// find lists what a Device finds on its network, with the state of each.
	find func(ctx context.Context, client srpc.Client) ([]foundMachine, error)
	// newCreateOp returns the operation that adds a machine at key.
	newCreateOp func(key, name, deviceKey string, identity *paper.Identity) world.Operation
	// readPaths reads the first settled paths of a mounted object.
	readPaths func(ctx context.Context, client srpc.Client) ([]machinePath, error)
}

// foundMachine is a printer or scanner that a Device finds.
type foundMachine struct {
	// identity is what the machine says about itself.
	identity *paper.Identity
	// state is what it is doing.
	state paper.State
}

// machinePath is one way to a machine.
type machinePath struct {
	// path is the Connection with its Device.
	path *s4wave_paper.Path
	// state is what the Device says the machine is doing.
	state paper.State
	// detail explains the state, or is empty.
	detail string
	// known is set once the Device answered or failed to.
	known bool
}

// machineEntry is a Printer or Scanner object.
type machineEntry struct {
	// key is the object key.
	key string
	// name is the display name.
	name string
}

// list reads every object of the kind in the Space.
func (k *paperKind) list(ctx context.Context, engine world.Engine) ([]machineEntry, error) {
	var out []machineEntry
	err := world.ExecTransaction(ctx, engine, false, func(ctx context.Context, ws world.WorldState) error {
		out = nil
		return world_types.IterateObjectsWithType(ctx, ws, k.typeID, func(key string) (bool, error) {
			name, err := k.readName(ctx, ws, key)
			out = append(out, machineEntry{key: key, name: name})
			return err == nil, err
		})
	})
	return out, err
}

// resolver returns the key of the object that query names by key or name. An
// empty query selects the only one in the Space.
func (k *paperKind) resolver(query string) func(context.Context, *sdk_engine.SDKEngine) (string, error) {
	return func(ctx context.Context, engine *sdk_engine.SDKEngine) (string, error) {
		// Match the query against each object.
		all, err := k.list(ctx, engine)
		if err != nil {
			return "", err
		}
		matches := slices.DeleteFunc(slices.Clone(all), func(e machineEntry) bool {
			return query != "" && e.key != query && !strings.EqualFold(e.name, query)
		})

		// Require exactly one, and name the choices otherwise.
		if len(matches) == 1 {
			return matches[0].key, nil
		}
		if len(all) == 0 {
			return "", errors.Errorf("the Space has no %s: find one with 'spacewave %s find' and add it", k.noun, k.noun)
		}
		names := make([]string, 0, len(all))
		for _, entry := range all {
			names = append(names, entry.name+" ("+entry.key+")")
		}
		if query == "" {
			return "", errors.Errorf("name a %s: %s", k.noun, strings.Join(names, ", "))
		}
		return "", errors.Errorf("%d %ss match %q: the Space has %s", len(matches), k.noun, query, strings.Join(names, ", "))
	}
}

// openDevice mounts a Device and opens what it finds on its network. It returns
// the found machines.
func (k *paperKind) openDevice(c *cli.Context, args *paperArgs, device string) (*objectMount, []foundMachine, error) {
	// Mount the Device.
	if device == "" {
		return nil, nil, errors.New("--device is required: name the Device whose network to search")
	}
	mount, err := args.mount(c, func(ctx context.Context, engine *sdk_engine.SDKEngine) (string, error) {
		key, _, err := resolveDeviceInWorld(ctx, engine, device)
		return key, err
	})
	if err != nil {
		return nil, nil, err
	}

	// Ask it for its machines.
	found, err := func() ([]foundMachine, error) {
		// Open the services the Device shares, only for this question.
		access, err := s4wave_device.NewSRPCDeviceResourceServiceClient(mount.TypedClient).
			AccessPaper(c.Context, &s4wave_device.AccessPaperRequest{})
		if err != nil {
			return nil, err
		}
		client, release, err := mount.client.openResource(access.GetResourceId())
		if err != nil {
			return nil, err
		}
		defer release()
		return k.find(c.Context, client)
	}()
	if err != nil {
		mount.release()
		return nil, nil, err
	}
	return mount, found, nil
}

// commands returns the commands that printers and scanners share.
func (k *paperKind) commands() []*cli.Command {
	return []*cli.Command{k.newListCommand(), k.newFindCommand(), k.newAddCommand()}
}

// newListCommand lists the Space's machines with each path to them.
func (k *paperKind) newListCommand() *cli.Command {
	var args paperArgs
	return &cli.Command{
		Name:  "ls",
		Usage: "list the " + k.noun + "s of the Space and the Devices that reach them",
		Flags: args.flags(),
		Action: func(c *cli.Context) error {
			// Read the objects of the Space.
			engine, release, _, err := mountSpaceWorldEngine(c.Context, c, args.statePath, args.sessionIdx, args.spaceID)
			if err != nil {
				return err
			}
			defer release()
			entries, err := k.list(c.Context, engine)
			if err != nil {
				return err
			}

			// Show one row for each path.
			rows := [][]string{{"NAME", "KEY", "DEVICE", "STATE"}}
			for _, entry := range entries {
				mount, err := args.mount(c, func(context.Context, *sdk_engine.SDKEngine) (string, error) { return entry.key, nil })
				if err != nil {
					return err
				}
				paths, err := k.readPaths(c.Context, mount.TypedClient)
				mount.release()
				if err != nil {
					return err
				}
				if len(paths) == 0 {
					rows = append(rows, []string{entry.name, entry.key, "none", ""})
				}
				for _, p := range paths {
					rows = append(rows, []string{entry.name, entry.key, p.path.GetDevice().GetDevice().GetLabel(), p.describe()})
				}
			}
			writeTable(os.Stdout, "", rows)
			return nil
		},
	}
}

// newFindCommand lists what a Device finds on its network.
func (k *paperKind) newFindCommand() *cli.Command {
	var args paperArgs
	var device string
	return &cli.Command{
		Name:  "find",
		Usage: "list the " + k.noun + "s that a Device finds on its network",
		Flags: args.flags(newPaperDeviceFlag(&device)),
		Action: func(c *cli.Context) error {
			// Search the Device's network, then show each machine's ID for add.
			mount, found, err := k.openDevice(c, &args, device)
			if err != nil {
				return err
			}
			defer mount.release()
			rows := [][]string{{"NAME", "MODEL", "STATE", "ID"}}
			for _, m := range found {
				rows = append(rows, []string{m.identity.GetName(), m.identity.GetMakeAndModel(), stateLabel(m.state), m.identity.GetId()})
			}
			writeTable(os.Stdout, "", rows)
			return nil
		},
	}
}

// newAddCommand adds a machine that a Device finds to the Space.
func (k *paperKind) newAddCommand() *cli.Command {
	var args paperArgs
	var device, name string
	return &cli.Command{
		Name:      "add",
		Usage:     "add a " + k.noun + " to the Space; other Devices that reach it connect on their own",
		ArgsUsage: "NAME-OR-ID",
		Flags: args.flags(newPaperDeviceFlag(&device), &cli.StringFlag{
			Name: "name", Usage: "display name (default: the " + k.noun + "'s own)", Destination: &name,
		}),
		Action: func(c *cli.Context) error {
			// Find the one machine the argument names.
			query := c.Args().First()
			if query == "" {
				return errors.Errorf("name the %s to add, as 'spacewave %s find' shows it", k.noun, k.noun)
			}
			mount, found, err := k.openDevice(c, &args, device)
			if err != nil {
				return err
			}
			defer mount.release()
			found = slices.DeleteFunc(found, func(m foundMachine) bool {
				return m.identity.GetId() != query && !strings.EqualFold(m.identity.GetName(), query)
			})
			if len(found) != 1 {
				return errors.Errorf("the Device finds %d %ss called %q", len(found), k.noun, query)
			}

			// Add it with the Device's Connection.
			identity := found[0].identity
			key := s4wave_paper.MachineKey(k.noun, cmp.Or(identity.GetUuid(), ulid.NewULID()))
			op := k.newCreateOp(key, cmp.Or(name, identity.GetName()), mount.ObjectKey, identity)
			if err := applyWorldOp(c, mount.Engine, op); err != nil {
				return err
			}
			_, err = os.Stdout.WriteString(key + "\n")
			return err
		},
	}
}

// describe returns the state of a path in words.
func (p *machinePath) describe() string {
	switch {
	case p.path.GetError() != "":
		return p.path.GetError()
	case p.state == paper.State_STATE_UNKNOWN && p.path.GetDevice().GetState() != s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_ONLINE:
		return "Device offline"
	case p.detail != "":
		return stateLabel(p.state) + ": " + p.detail
	default:
		return stateLabel(p.state)
	}
}

// newPaperDeviceFlag selects the Device whose network a command searches.
func newPaperDeviceFlag(device *string) cli.Flag {
	return &cli.StringFlag{
		Name: "device", Aliases: []string{"d"}, Usage: "Device whose network to search, by label or key", Destination: device,
	}
}

// stateLabel returns a machine's state as a word.
func stateLabel(state paper.State) string {
	return strings.ToLower(strings.TrimPrefix(state.String(), "STATE_"))
}

// readSettled reads snapshots until every path in one is known, or the wait
// ends, and returns the last. A path is known once its Device answered or
// failed to.
func readSettled(ctx context.Context, watch func(ctx context.Context, emit func([]machinePath) error) error) ([]machinePath, error) {
	// Bound the wait for Devices that are off.
	waitCtx, cancel := context.WithTimeout(ctx, pathWait)
	defer cancel()
	settled := errors.New("settled")
	var last []machinePath
	err := watch(waitCtx, func(paths []machinePath) error {
		last = paths
		if slices.ContainsFunc(paths, func(p machinePath) bool { return !p.known }) {
			return nil
		}
		return settled
	})
	if err == settled || (waitCtx.Err() != nil && ctx.Err() == nil) {
		return last, nil
	}
	return last, err
}
