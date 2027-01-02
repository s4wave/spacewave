//go:build !js

// Package core_paper serves the printers and scanners a Device can reach to the
// writers of a Space, and records in the Space which ones it reaches.
package core_paper

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/paper"
	paper_lan "github.com/s4wave/spacewave/paper/lan"
	paper_printer "github.com/s4wave/spacewave/paper/printer"
	paper_printer_ipp "github.com/s4wave/spacewave/paper/printer/ipp"
	paper_scanner "github.com/s4wave/spacewave/paper/scanner"
	paper_scanner_escl "github.com/s4wave/spacewave/paper/scanner/escl"
	s4wave_paper "github.com/s4wave/spacewave/sdk/paper"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// version is the controller version.
var version = controller.MustParseVersion("0.0.1")

// Controller serves PrinterService and ScannerService on a Session bus, and
// records the Device's Connections. It holds no equipment. It searches the
// network only while a caller asks or the Space has a machine to connect.
type Controller struct {
	// le logs refused peers.
	le *logrus.Entry
	// b is the Session bus that carries the streams.
	b bus.Bus
	// protocolID is the protocol of the calls.
	protocolID protocol.ID
	// admit refuses peers that may not write to the Space.
	admit transport.StreamAdmission
	// connect contains the loops that record Connections.
	connect []func(context.Context) error
	// server dispatches the calls of admitted peers.
	server *srpc.Server
	// engine is the World of the Space.
	engine *world.BusEngine
	// ctx ends every call when the controller closes.
	ctx context.Context
	// cancel ends ctx.
	cancel context.CancelFunc
}

// NewFactory builds the controller factory for a Session bus. The controller
// finds printers over IPP and scanners over eSCL.
func NewFactory(b bus.Bus) controller.Factory {
	client := paper_lan.NewHTTPClient()
	return NewDirectoryFactory(b,
		paper_printer_ipp.NewDirectory(client, paper_printer_ipp.NewCUPSClient(), paper_printer_ipp.DefaultCUPS),
		paper_scanner_escl.NewDirectory(client))
}

// NewDirectoryFactory builds a controller factory that serves the given
// directories.
func NewDirectoryFactory(b bus.Bus, printers paper_printer.Directory, scanners paper_scanner.Directory) controller.Factory {
	return bus.NewBusFactory(
		b,
		paper.ConfigID,
		version,
		func() *paper.Config { return &paper.Config{} },
		func(le *logrus.Entry, b bus.Bus, conf *paper.Config) (controller.Controller, error) {
			return NewController(le, b, conf, printers, scanners)
		},
	)
}

// NewController constructs a controller that serves the given directories.
func NewController(
	le *logrus.Entry,
	b bus.Bus,
	conf *paper.Config,
	printers paper_printer.Directory,
	scanners paper_scanner.Directory,
) (*Controller, error) {
	// Register both services on one mux.
	if err := conf.Validate(); err != nil {
		return nil, err
	}
	mux := srpc.NewMux()
	if err := paper_printer.SRPCRegisterPrinterService(mux, &printerServer{directory: printers}); err != nil {
		return nil, err
	}
	if err := paper_scanner.SRPCRegisterScannerService(mux, &scannerServer{directory: scanners}); err != nil {
		return nil, err
	}

	// Record the Connections to each kind of machine.
	engine := world.NewBusEngine(nil, b, conf.GetEngineId())
	printerConnector := &connector[paper_printer.Driver, *paper_printer.Printer]{
		le: le, engine: engine, deviceKey: conf.GetDeviceObjectKey(),
		typeID: s4wave_paper.PrinterTypeID, readUUID: s4wave_paper.ReadPrinterUUID, directory: printers,
	}
	scannerConnector := &connector[paper_scanner.Driver, *paper_scanner.Scanner]{
		le: le, engine: engine, deviceKey: conf.GetDeviceObjectKey(),
		typeID: s4wave_paper.ScannerTypeID, readUUID: s4wave_paper.ReadScannerUUID, directory: scanners,
	}

	// Admit the writers of the Space, since printing and scanning act on the
	// world around the Device.
	ctx, cancel := context.WithCancel(context.Background())
	return &Controller{
		le: le, b: b, protocolID: protocol.ID(conf.GetProtocolId()),
		admit: transport.SpaceWriters(conf.GetSpaceId()), server: srpc.NewServer(mux),
		connect: []func(context.Context) error{printerConnector.run, scannerConnector.run},
		engine:  engine, ctx: ctx, cancel: cancel,
	}, nil
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(paper.ControllerID, version, "printers and scanners of a Device")
}

// Execute records the Device's Connections until ctx ends.
func (c *Controller) Execute(ctx context.Context) error {
	c.engine.SetContext(ctx)
	group, ctx := errgroup.WithContext(ctx)
	for _, connect := range c.connect {
		group.Go(func() error { return connect(ctx) })
	}
	return group.Wait()
}

// HandleDirective handles the streams of the controller's protocol.
func (c *Controller) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	dir, ok := di.GetDirective().(link.HandleMountedStream)
	if !ok || dir.HandleMountedStreamProtocolID() != c.protocolID {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]link.MountedStreamHandler{c}), nil)
}

// HandleMountedStream serves one call without blocking the link.
func (c *Controller) HandleMountedStream(ctx context.Context, ms link.MountedStream) error {
	if ms.GetOpenOpts().Unreliable {
		return errors.New("printing and scanning require a reliable stream")
	}
	go c.serve(ctx, ms)
	return nil
}

// Close ends every call.
func (c *Controller) Close() error {
	c.cancel()
	return nil
}

// serve admits a peer and runs its call.
func (c *Controller) serve(linkCtx context.Context, ms link.MountedStream) {
	// End the call with the controller or the link.
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	stop := context.AfterFunc(linkCtx, cancel)
	defer stop()

	// Refuse a peer before reading its request.
	stream, err := c.admit(ctx, c.b, ms)
	defer stream.Close()
	if err != nil {
		if ctx.Err() == nil {
			c.le.WithError(err).WithField("remote-peer", ms.GetPeerID().String()).Warn("paper peer refused")
		}
		return
	}

	// Keep the link while the call runs.
	_, ref, err := c.b.AddDirective(ctx, link.NewEstablishLinkWithPeer(ms.GetLink().GetLocalPeer(), ms.GetPeerID()), nil)
	if err != nil {
		return
	}
	defer ref.Release()
	c.server.HandleStream(ctx, stream)
}

// _ is a type assertion.
var (
	_ controller.Controller     = (*Controller)(nil)
	_ link.MountedStreamHandler = (*Controller)(nil)
)
