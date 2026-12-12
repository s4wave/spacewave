package s4wave_world

import (
	"fmt"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/world"
)

// TestOperationResponsesPreserveTypedErrors checks the error representation
// after protobuf transport for both World and object operations.
func TestOperationResponsesPreserveTypedErrors(t *testing.T) {
	for _, code := range []string{"VERSION_MISMATCH", "VALIDATION", "LIMIT"} {
		// Decode each wire response before checking the public Go error contract.
		worldResponse := &ApplyWorldOpResponse{RejectionCode: code, RejectionMessage: "Change rejected"}
		objectResponse := &ApplyObjectOpResponse{RejectionCode: code, RejectionMessage: "Change rejected"}
		worldData, err := worldResponse.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		objectData, err := objectResponse.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		worldDecoded := &ApplyWorldOpResponse{}
		if err := worldDecoded.UnmarshalVT(worldData); err != nil {
			t.Fatal(err)
		}
		objectDecoded := &ApplyObjectOpResponse{}
		if err := objectDecoded.UnmarshalVT(objectData); err != nil {
			t.Fatal(err)
		}

		// Callers can branch on the stable code without parsing human prose.
		for _, result := range []error{worldDecoded.GetError(), objectDecoded.GetError()} {
			var rejection *world.OperationRejection
			if !errors.As(result, &rejection) || rejection.Code != code || rejection.Message != "Change rejected" {
				t.Fatalf("rejection = %#v, want %s", result, code)
			}
		}
	}

	// Unhandled operations and missing objects retain their sentinels, and
	// successful responses stay nil.
	for _, result := range []error{
		(&ApplyWorldOpResponse{ErrorCode: WorldErrorCode_WORLD_ERROR_CODE_UNHANDLED_OP}).GetError(),
		(&ApplyObjectOpResponse{ErrorCode: WorldErrorCode_WORLD_ERROR_CODE_UNHANDLED_OP}).GetError(),
	} {
		if !errors.Is(result, world.ErrUnhandledOp) {
			t.Fatalf("unhandled error = %v", result)
		}
	}
	if result := (&AccessTypedObjectResponse{ErrorCode: WorldErrorCode_WORLD_ERROR_CODE_OBJECT_NOT_FOUND}).GetError(); !errors.Is(result, world.ErrObjectNotFound) {
		t.Fatalf("missing object error = %v", result)
	}
	if (&ApplyWorldOpResponse{}).GetError() != nil || (&ApplyObjectOpResponse{}).GetError() != nil {
		t.Fatal("successful response returned an error")
	}
}

// TestErrorCodesPreserveSentinelIdentity checks that wrapped ErrReplayWaits,
// ErrDurabilityUnknown, and ErrSuperseded survive protobuf transport through
// error_codes with both errors.Is identity and custom message text intact.
func TestErrorCodesPreserveSentinelIdentity(t *testing.T) {
	// Exercise each folded sentinel through wire round-trips.
	cases := []struct {
		name     string
		sentinel error
		wrapped  error
	}{
		{"replay waits", sobject.ErrReplayWaits, fmt.Errorf("waiting on plugin approval: %w", sobject.ErrReplayWaits)},
		{"durability unknown", world.ErrDurabilityUnknown, fmt.Errorf("commit ack lost: %w", world.ErrDurabilityUnknown)},
		{"superseded", world.ErrSuperseded, fmt.Errorf("writer lease expired at seqno 5: %w", world.ErrSuperseded)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Round-trip through NewTransactionResponse, ApplyWorldOpResponse, and ExecuteWorldBatchResponse.
			codes := srpc.ErrorCodesOf(tc.wrapped)
			if len(codes) == 0 {
				t.Fatalf("no starpc error codes for %v", tc.wrapped)
			}
			txData, err := (&NewTransactionResponse{ErrorMessage: tc.wrapped.Error(), ErrorCodes: codes}).MarshalVT()
			if err != nil {
				t.Fatal(err)
			}
			txDecoded := &NewTransactionResponse{}
			if err := txDecoded.UnmarshalVT(txData); err != nil {
				t.Fatal(err)
			}
			opData, err := (&ApplyWorldOpResponse{ErrorMessage: tc.wrapped.Error(), ErrorCodes: codes}).MarshalVT()
			if err != nil {
				t.Fatal(err)
			}
			opDecoded := &ApplyWorldOpResponse{}
			if err := opDecoded.UnmarshalVT(opData); err != nil {
				t.Fatal(err)
			}
			batchData, err := (&ExecuteWorldBatchResponse{ErrorMessage: tc.wrapped.Error(), ErrorCodes: codes}).MarshalVT()
			if err != nil {
				t.Fatal(err)
			}
			batchDecoded := &ExecuteWorldBatchResponse{}
			if err := batchDecoded.UnmarshalVT(batchData); err != nil {
				t.Fatal(err)
			}

			// Verify each decoded response restores sentinel identity and wrapped text.
			for _, got := range []error{
				ErrorFromCodes(txDecoded.GetErrorMessage(), txDecoded.GetErrorCodes()),
				opDecoded.GetError(),
				batchDecoded.GetError(),
			} {
				if !errors.Is(got, tc.sentinel) {
					t.Fatalf("decoded error = %v, want errors.Is(%v)", got, tc.sentinel)
				}
				if got.Error() != tc.wrapped.Error() {
					t.Fatalf("decoded message = %q, want %q", got.Error(), tc.wrapped.Error())
				}
			}
		})
	}
}
