package resource_session

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/provider/spacewave/clouderror"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// globeRefusals maps the cloud's globe error codes to refusals.
var globeRefusals = map[string]s4wave_session.GlobeRefusal{
	"globe_unavailable": s4wave_session.GlobeRefusal_GLOBE_REFUSAL_UNAVAILABLE,
	"globe_disabled":    s4wave_session.GlobeRefusal_GLOBE_REFUSAL_DISABLED,
	"globe_denied":      s4wave_session.GlobeRefusal_GLOBE_REFUSAL_DENIED,
	"globe_allowance":   s4wave_session.GlobeRefusal_GLOBE_REFUSAL_ALLOWANCE,
	"globe_upstream":    s4wave_session.GlobeRefusal_GLOBE_REFUSAL_UPSTREAM,
}

// StartGlobeSession opens a globe session for the session's account. A
// refusal the cloud names is a state of the response; any other failure is an
// error.
func (r *SpacewaveSessionResource) StartGlobeSession(
	ctx context.Context,
	req *s4wave_session.StartGlobeSessionRequest,
) (*s4wave_session.StartGlobeSessionResponse, error) {
	// Resolve the current signer and the tile route.
	cli, err := r.swAcc.GetSessionClient()
	if err != nil {
		return nil, err
	}
	tilesURL, err := cli.GlobeTilesURL()
	if err != nil {
		return nil, err
	}

	// Open the session, reporting a named refusal as a state.
	open, err := cli.StartGlobeSession(ctx)
	if err != nil {
		var ce *clouderror.Error
		if !errors.As(err, &ce) {
			return nil, err
		}
		reason, ok := globeRefusals[ce.Code]
		if !ok {
			return nil, err
		}
		refused := &s4wave_session.GlobeSessionRefused{Reason: reason}
		if reason == s4wave_session.GlobeRefusal_GLOBE_REFUSAL_ALLOWANCE && ce.RetryAfterSeconds > 0 {
			refused.RetryAtMs = time.Now().Add(time.Duration(ce.RetryAfterSeconds) * time.Second).UnixMilli()
		}
		return &s4wave_session.StartGlobeSessionResponse{
			State: &s4wave_session.StartGlobeSessionResponse_Refused{Refused: refused},
		}, nil
	}
	return &s4wave_session.StartGlobeSessionResponse{
		State: &s4wave_session.StartGlobeSessionResponse_Opened{
			Opened: &s4wave_session.GlobeSessionOpened{Session: open, TilesUrl: tilesURL},
		},
	}, nil
}
