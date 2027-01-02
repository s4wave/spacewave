package store_kvtx_redis

import (
	"errors"
	"testing"

	"github.com/gomodule/redigo/redis"
	"github.com/s4wave/spacewave/db/kvtx"
)

// mapConn answers the commands of a transaction from a fixed set of keys. A
// server queues a MULTI connection's writes, so reads never see them.
type mapConn struct {
	// Conn panics on a command the tests do not send.
	redis.Conn
	// keys are the stored keys.
	keys map[string]string
}

// Do answers GET and EXISTS from the stored keys and queues any other command.
func (c *mapConn) Do(command string, args ...any) (any, error) {
	switch command {
	case "GET":
		if value, ok := c.keys[string(args[0].([]byte))]; ok {
			return []byte(value), nil
		}
		return nil, nil
	case "EXISTS":
		if _, ok := c.keys[string(args[0].([]byte))]; ok {
			return int64(1), nil
		}
		return int64(0), nil
	default:
		return "QUEUED", nil
	}
}

// Err reports a healthy connection.
func (c *mapConn) Err() error { return nil }

// Close does nothing.
func (c *mapConn) Close() error { return nil }

// newMapStore returns a store whose connections answer from keys.
func newMapStore(t *testing.T, keys map[string]string) *Store {
	t.Helper()
	return NewStore(t.Context(), &redis.Pool{
		Dial: func() (redis.Conn, error) { return &mapConn{keys: keys}, nil },
	})
}

// TestTxExistsSeesOwnWrites checks that Exists reports the keys a transaction
// has set and deleted before its commit, as Get does.
func TestTxExistsSeesOwnWrites(t *testing.T) {
	// Delete the stored key and set a new one.
	ctx := t.Context()
	tx, err := newMapStore(t, map[string]string{"stored": "x"}).NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if err := tx.Delete(ctx, []byte("stored")); err != nil {
		t.Fatal(err)
	}
	if err := tx.Set(ctx, []byte("new"), []byte("y")); err != nil {
		t.Fatal(err)
	}

	// Exists and Get agree on both keys.
	for key, want := range map[string]bool{"stored": false, "new": true} {
		if _, found, err := tx.Get(ctx, []byte(key)); err != nil || found != want {
			t.Fatalf("Get(%s) found %v, %v, want %v", key, found, err, want)
		}
		if found, err := tx.Exists(ctx, []byte(key)); err != nil || found != want {
			t.Fatalf("Exists(%s) = %v, %v, want %v", key, found, err, want)
		}
	}
}

// TestTxCommitAfterDiscard checks that a commit of a discarded transaction
// fails, so its caller does not take the dropped writes as stored.
func TestTxCommitAfterDiscard(t *testing.T) {
	// Discard a transaction that holds a write.
	ctx := t.Context()
	tx, err := newMapStore(t, nil).NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Set(ctx, []byte("lost"), []byte("x")); err != nil {
		t.Fatal(err)
	}
	tx.Discard()

	// Its commit reports that the write was dropped.
	if err := tx.Commit(ctx); !errors.Is(err, kvtx.ErrDiscarded) {
		t.Fatalf("Commit after Discard = %v", err)
	}
}
