package debug_trace

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/sirupsen/logrus"
)

func TestServeTraceRejectsNonNumericSecondsSuffix(t *testing.T) {
	// Configure a 1s capture; "?seconds=1m" must NOT be parsed as "1ms".
	ctrl := &Controller{
		BusController: bus.NewBusController(
			logrus.NewEntry(logrus.New()),
			nil,
			&Config{TraceDurationSeconds: 1},
			ControllerID,
			Version,
			controllerDescrip,
		),
	}
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/debugz/trace?seconds=1m", nil).WithContext(ctx)
	rec := httptest.NewRecorder()

	ctrl.ServeHTTP(rec, req)
	if ctx.Err() == nil {
		t.Fatal("serveTrace parsed ?seconds=1m as 1ms and finished before request context expired")
	}
}
