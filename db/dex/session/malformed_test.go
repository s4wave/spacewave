package dex_session

import (
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

// TestReceiveBlockRejectsMalformedRef checks that a ref that cannot name a
// block ends the transfer at its init message, before any buffer is allocated.
func TestReceiveBlockRejectsMalformedRef(t *testing.T) {
	// Open paired sessions and send an init whose hash is too short.
	s1, s2 := newTestPair()
	defer s1.Close()
	defer s2.Close()
	ref := &block.BlockRef{Hash: &hash.Hash{HashType: hash.HashType_HashType_SHA256, Hash: []byte("short")}}
	go func() { _ = s1.SendInit(7, ref, defaultMaxBlockSize) }()

	// Receive it, which must not wait for a chunk.
	errCh := make(chan error, 1)
	go func() {
		_, _, _, err := s2.ReceiveBlock(0)
		errCh <- err
	}()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("accepted a malformed ref")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiting for the data of a malformed ref")
	}
}

// TestReceiveBlockRejectsEmptyChunk checks that a chunk without data that does
// not end the transfer fails it, so a peer cannot hold the receiver forever.
func TestReceiveBlockRejectsEmptyChunk(t *testing.T) {
	// Send an init, then empty chunks until the receiver closes.
	s1, s2 := newTestPair()
	defer s1.Close()
	defer s2.Close()
	_, ref := buildTestData(t, 100)
	go func() {
		err := s1.SendInit(8, ref, 100)
		for err == nil {
			err = s1.SendChunk(8, nil, false)
		}
	}()

	// Receive the transfer.
	errCh := make(chan error, 1)
	go func() {
		_, _, _, err := s2.ReceiveBlock(0)
		errCh <- err
	}()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("accepted an empty chunk")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("receiving empty chunks forever")
	}
}
