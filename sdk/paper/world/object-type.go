// Package s4wave_paper_world declares the ObjectTypes of printers and scanners.
package s4wave_paper_world

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	s4wave_paper "github.com/s4wave/spacewave/sdk/paper"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

var (
	// PrinterType is the ObjectType for Printer objects.
	PrinterType = newType(s4wave_paper.PrinterTypeID, func(ctx context.Context, b bus.Bus, ws world.WorldState, key string, printer *s4wave_paper.Printer) srpc.Invoker {
		return s4wave_paper.NewPrinterResource(b, ws, objecttype.SessionPeerIDFromContext(ctx), key, printer).GetMux()
	})
	// ScannerType is the ObjectType for Scanner objects.
	ScannerType = newType(s4wave_paper.ScannerTypeID, func(ctx context.Context, b bus.Bus, ws world.WorldState, key string, scanner *s4wave_paper.Scanner) srpc.Invoker {
		return s4wave_paper.NewScannerResource(b, ws, objecttype.SessionPeerIDFromContext(ctx), key, scanner).GetMux()
	})
	// ConnectionType is the ObjectType for Connection objects. It serves no
	// calls, since viewers use the Printer or Scanner.
	ConnectionType = newType(s4wave_paper.ConnectionTypeID, func(context.Context, bus.Bus, world.WorldState, string, *s4wave_paper.Connection) srpc.Invoker {
		return srpc.NewMux()
	})
)

// newType builds an ObjectType that reads the object's block and serves it.
func newType[T any, PT block.Ptr[T]](
	typeID string,
	serve func(ctx context.Context, b bus.Bus, ws world.WorldState, key string, body PT) srpc.Invoker,
) objecttype.ObjectType {
	return objecttype.NewObjectType(typeID, func(
		ctx context.Context, _ *logrus.Entry, b bus.Bus, _ world.Engine, ws world.WorldState, key string,
	) (srpc.Invoker, func(), error) {
		if ws == nil {
			return nil, nil, objecttype.ErrWorldStateRequired
		}
		body, err := world.LookupObjectBody[T, PT](ctx, ws, key)
		if err != nil {
			return nil, nil, err
		}
		return serve(ctx, b, ws, key, body), func() {}, nil
	})
}
