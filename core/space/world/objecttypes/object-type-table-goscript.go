//go:build goscript

package objecttypes

import (
	s4wave_timeseries "github.com/s4wave/spacewave/sdk/timeseries"
	s4wave_timeseries_world "github.com/s4wave/spacewave/sdk/timeseries/world"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
)

// compiledObjectTypes adds TimeSeries, whose readers use only the stored
// segment format, so a browser opens a recorder's history itself.
var compiledObjectTypes = extendObjectTypes(commonObjectTypes, map[string]objecttype.ObjectType{
	s4wave_timeseries.TypeID: s4wave_timeseries_world.TimeSeriesType,
})
