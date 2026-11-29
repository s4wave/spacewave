package s4wave_timeseries_world

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/world"
	s4wave_timeseries "github.com/s4wave/spacewave/sdk/timeseries"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

// TimeSeriesType exposes timeseries objects to readers.
var TimeSeriesType = objecttype.NewObjectType(s4wave_timeseries.TypeID, TimeSeriesFactory)

// TimeSeriesFactory serves a timeseries object through the granting World
// state.
func TimeSeriesFactory(_ context.Context, _ *logrus.Entry, _ bus.Bus, engine world.Engine, ws world.WorldState, key string) (srpc.Invoker, func(), error) {
	if ws == nil {
		return nil, nil, objecttype.ErrWorldStateRequired
	}
	return s4wave_timeseries.NewResource(ws, engine, key).GetMux(), func() {}, nil
}
