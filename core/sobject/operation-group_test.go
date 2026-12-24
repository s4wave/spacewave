package sobject

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/sirupsen/logrus"
)

// TestAddLocalOperations writes groups holding operations that cannot be
// encoded or identified, through a state write that succeeds, is refused, or
// has an unknown outcome. The group takes one state write, every signed
// operation shares its result, and only signed operations reach the state, each
// linked after the one before it.
func TestAddLocalOperations(t *testing.T) {
	errRefused := errors.New("refused")
	errEncode := errors.New("cannot encode")
	for _, tc := range []struct {
		name  string
		write error
	}{
		{"stored", nil},
		{"refused", errRefused},
		{"unknown", ErrStateWriteUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Hold the state behind a lock whose write returns the result.
			peers := createMockPeers(t, 1)
			key := mustPrivKeys(t, peers)[0]
			base, _ := newTestSOState(t, peers)
			var written []*SOState
			host := NewSOHost(nil, nil, func(context.Context, string) (SOStateLock, error) {
				return NewSOStateLock(base, func(_ context.Context, next *SOState, _ ...*SOConfigChange) error {
					written = append(written, next)
					return tc.write
				}, func() {}), nil
			}, mockSharedObjectID)

			// Write five operations: the second cannot be encoded, and the
			// receipt of the fourth is already published. Each reads the
			// receipt before it when it is encoded.
			const unencoded, unidentified = 1, 3
			ops := make([]*GroupedOperation, 5)
			for i := range ops {
				ops[i] = &GroupedOperation{
					Receipt: &SignedOperationReceipt{},
					Encode: func() ([]byte, error) {
						if i == unencoded {
							return nil, errEncode
						}
						if i == 1 || i > 2 {
							if len(ops[i-1].Receipt.OpHash()) == 0 {
								t.Errorf("operation %d was encoded before the one before it was identified", i)
							}
						}
						return []byte(strconv.Itoa(i)), nil
					},
				}
			}
			other := []byte("another operation")
			ops[unidentified].Receipt.Publish(&SOOperationPosition{OpHash: other})
			host.AddLocalOperations(t.Context(), logrus.New().WithField("test", t.Name()), testStepFactorySet(), key, ops)

			// One write holds the signed operations and no other.
			if len(written) != 1 || len(written[0].GetOps()) != 3 {
				t.Fatalf("%d state writes, want 1 holding 3 operations", len(written))
			}
			var prev []byte
			for i, op := range ops {
				// A failed operation has its own error and no position.
				if i == unencoded || i == unidentified {
					if op.Err == nil || op.Position != nil || errors.Is(op.Err, ErrStateWriteUnknown) {
						t.Fatalf("operation %d: %v at %v, want its own error and no position", i, op.Err, op.Position)
					}
					continue
				}

				// A signed one shares the write's result.
				if !errors.Is(op.Err, tc.write) || (op.Position != nil) != (tc.write == nil) {
					t.Fatalf("operation %d: %v at %v, want %v", i, op.Err, op.Position, tc.write)
				}
				hash := op.Receipt.OpHash()
				held := false
				for _, signed := range written[0].GetOps() {
					if !bytes.Equal(signed.Hash(), hash) {
						continue
					}
					inner, err := signed.UnmarshalInner()
					if err != nil {
						t.Fatal(err)
					}
					held = bytes.Equal(inner.GetPrevOpHash(), prev)
				}
				if !held {
					t.Fatalf("the state does not hold operation %d after the one before it", i)
				}
				prev = hash
			}
			if len(base.GetOps()) != 0 {
				t.Fatal("the group changed the state it was signed from")
			}
		})
	}
}
