package kvtx_vlogger

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_kvtest "github.com/s4wave/spacewave/db/kvtx/kvtest"
	sinmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/sirupsen/logrus"
)

func TestVlogger(t *testing.T) {
	// Configure a verbose logger for the KV store contract checks.
	ctx := context.Background()
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	le := logrus.NewEntry(log)

	// Run the KV store contract checks through the verbose wrapper.
	var underlyingStore kvtx.Store = sinmem.NewStore()
	vstore := NewVLogger(le, underlyingStore)
	if err := kvtx_kvtest.TestAll(ctx, vstore); err != nil {
		t.Fatal(err.Error())
	}
}

func TestKeyForLoggingRedactsKeyMaterial(t *testing.T) {
	// Prepare key material whose contents must stay out of verbose logs.
	const secret = "password=correct-horse-battery-staple"

	// Capture verbose log output for the key redaction check.
	logBuf := bytes.NewBuffer(nil)
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	log.SetOutput(logBuf)
	le := logrus.NewEntry(log)

	// Acquire a writable transaction through the verbose store wrapper.
	var underlyingStore kvtx.Store = sinmem.NewStore()
	vstore := NewVLogger(le, underlyingStore)
	tx, err := vstore.NewTransaction(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Write the sensitive key through the verbose transaction.
	if err := tx.Set(context.Background(), []byte(secret), []byte("value")); err != nil {
		t.Fatal(err)
	}

	// Check that verbose logs describe key structure without revealing contents.
	output := logBuf.String()
	if strings.Contains(output, secret) {
		t.Fatalf("vlogger exposed key material in logs: %s", output)
	}
	if !strings.Contains(output, "len=") {
		t.Fatalf("vlogger did not include structural key summary: %s", output)
	}
}

type typedCommitStore struct {
	kvtx.Store
}

func (s *typedCommitStore) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	tx, err := s.Store.NewTransaction(ctx, write)
	if err != nil {
		return nil, err
	}
	return &typedCommitTx{Tx: tx}, nil
}

type typedCommitTx struct {
	kvtx.Tx
}

func (t *typedCommitTx) Commit(ctx context.Context) error {
	if err := t.Tx.Commit(ctx); err != nil {
		return err
	}
	return errors.Join(errors.New("wrapped logger commit conflict"), kvtx.ErrInvalidSnapshot)
}

func TestVloggerPreservesInvalidSnapshot(t *testing.T) {
	// Wrap a store whose commit reports a typed snapshot conflict.
	store := &typedCommitStore{Store: sinmem.NewStore()}
	log := logrus.New()
	vstore := NewVLogger(logrus.NewEntry(log), store)
	tx, err := vstore.NewTransaction(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Check that verbose transaction logging preserves the typed commit error.
	err = tx.Commit(context.Background())
	if !errors.Is(err, kvtx.ErrInvalidSnapshot) {
		t.Fatalf("commit error = %v, want ErrInvalidSnapshot", err)
	}
}

// boundStore is an in-memory store that declares it bounds reads.
type boundStore struct{ kvtx.Store }

// SupportsBoundReads reports that the store honors kvtx.WithBoundReads.
func (boundStore) SupportsBoundReads() bool { return true }

// TestVloggerForwardsBoundReads checks that the verbose wrapper reports the
// wrapped store's bounded reads, since a Volume opened verbose holds upkeep
// only when it does.
func TestVloggerForwardsBoundReads(t *testing.T) {
	le := logrus.NewEntry(logrus.New())
	if !NewVLogger(le, boundStore{sinmem.NewStore()}).SupportsBoundReads() {
		t.Fatal("the wrapper hid a store that bounds reads")
	}
	if NewVLogger(le, sinmem.NewStore()).SupportsBoundReads() {
		t.Fatal("the wrapper reported bounded reads for a store without them")
	}
}
