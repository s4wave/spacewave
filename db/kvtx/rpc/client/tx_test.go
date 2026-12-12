package kvtx_rpc_client

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_rpc "github.com/s4wave/spacewave/db/kvtx/rpc"
)

func TestErrorCodesRoundTripOnComplete(t *testing.T) {
	// Encode a transaction completion carrying a wrapped sentinel identity.
	sourceErr := errors.Join(errors.New("backend page diagnostic"), kvtx.ErrInvalidSnapshot)
	want := &kvtx_rpc.KvtxTransactionComplete{
		Error:      sourceErr.Error(),
		ErrorCodes: srpc.ErrorCodesOf(sourceErr),
	}
	data, err := want.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}

	// Decode the completion from its wire representation.
	got := new(kvtx_rpc.KvtxTransactionComplete)
	if err := got.UnmarshalVT(data); err != nil {
		t.Fatal(err)
	}

	// Verify the completion retains its error codes and diagnostic text.
	if !slices.Equal(got.GetErrorCodes(), want.GetErrorCodes()) {
		t.Fatalf("error codes = %v, want %v", got.GetErrorCodes(), want.GetErrorCodes())
	}
	if got.GetError() != want.GetError() {
		t.Fatalf("diagnostic = %q, want %q", got.GetError(), want.GetError())
	}

	// Verify the decoded error codes reconstruct the snapshot error identity.
	rebuilt := srpc.NewRemoteError(got.GetError(), got.GetErrorCodes()...)
	if !errors.Is(rebuilt, kvtx.ErrInvalidSnapshot) {
		t.Fatalf("round-trip error = %v, want ErrInvalidSnapshot", rebuilt)
	}
	if !strings.Contains(rebuilt.Error(), "backend page diagnostic") {
		t.Fatalf("round-trip error = %v, want diagnostic text", rebuilt)
	}
}
