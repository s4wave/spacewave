package resource_unixfs

import (
	"bytes"
	"context"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	s4wave_unixfs "github.com/s4wave/spacewave/sdk/unixfs"
)

// clonedMessage is a message that copies itself.
type clonedMessage[T any] interface {
	// CloneVT returns a deep copy of the message.
	CloneVT() T
}

// stalledStream is the server side of a stream whose client does not read.
type stalledStream[T clonedMessage[T]] struct {
	srpc.Stream
	ctx context.Context
	// sent carries each message. It has no buffer, so Send blocks for the test.
	sent chan T
}

// newStalledStream constructs a stalledStream that ends with ctx.
func newStalledStream[T clonedMessage[T]](ctx context.Context) *stalledStream[T] {
	return &stalledStream[T]{ctx: ctx, sent: make(chan T)}
}

// Context returns the context of the call.
func (s *stalledStream[T]) Context() context.Context {
	return s.ctx
}

// Send blocks until the test receives a copy of msg. The server may reuse the
// buffers of msg once Send returns, as it may when Send encodes the message.
func (s *stalledStream[T]) Send(msg T) error {
	select {
	case s.sent <- msg.CloneVT():
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

// SendAndClose sends the last message.
func (s *stalledStream[T]) SendAndClose(msg T) error {
	return s.Send(msg)
}

// recvStalled takes the next message the server sends.
func recvStalled[T clonedMessage[T]](t *testing.T, strm *stalledStream[T], done <-chan error) (T, error) {
	t.Helper()
	select {
	case msg := <-strm.sent:
		return msg, nil
	case err := <-done:
		if err == nil {
			err = io.EOF
		}
		var none T
		return none, err
	case <-time.After(30 * time.Second):
		t.Fatal("the server sent nothing")
		panic("unreachable")
	}
}

// uploadWhileStalled uploads one file and fails if the upload cannot commit.
func uploadWhileStalled(
	t *testing.T,
	ctx context.Context,
	rootSvc s4wave_unixfs.SRPCFSHandleResourceServiceClient,
	name string,
	data []byte,
) {
	// Bound the upload so a held barrier fails the test.
	t.Helper()
	uploadCtx, uploadCancel := context.WithTimeout(ctx, 10*time.Second)
	defer uploadCancel()
	uploadTreeFileViaResource(t, uploadCtx, rootSvc, name, data)
}

// TestFSHandleResourceReadStreamStalledClient checks that a client that stops
// reading a file does not stop uploads to the tree, and that the client still
// reads the one version it opened.
func TestFSHandleResourceReadStreamStalledClient(t *testing.T) {
	// Start the filesystem resource testbed.
	ctx, resClient, rootHandle, rootRes, cleanup := setupFSHandleResourceClient(t)
	defer cleanup()
	rootSvc, releaseRoot := openRootFileService(t, resClient)
	defer releaseRoot()

	// Upload a file of several frames and open it.
	before := uploadTestPatternBytes(3*fsHandleMaxReadSize + 1000)
	uploadTreeFileViaResource(t, ctx, rootSvc, "stream.bin", before)
	fileHandle, err := rootHandle.Lookup(ctx, "stream.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer fileHandle.Release()
	fileRes := rootRes.newChildResource(fileHandle, []string{"stream.bin"})

	// Read one frame, then leave the server blocked on the next.
	streamCtx, streamCancel := context.WithCancel(ctx)
	defer streamCancel()
	strm := newStalledStream[*s4wave_unixfs.HandleReadStreamResponse](streamCtx)
	done := make(chan error, 1)
	go func() { done <- fileRes.ReadStream(&s4wave_unixfs.HandleReadStreamRequest{}, strm) }()
	first, err := recvStalled(t, strm, done)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.GetVersion()) == 0 {
		t.Fatal("the first frame has no version")
	}
	got := first.GetData()

	// Replace the file while the stream is stalled.
	after := bytes.Repeat([]byte{0xee}, len(before))
	uploadWhileStalled(t, ctx, rootSvc, "stream.bin", after)

	// Finish the stream and require the content it opened.
	for {
		frame, err := recvStalled(t, strm, done)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(frame.GetVersion()) != 0 {
			t.Fatal("a later frame carries a version")
		}
		got = append(got, frame.GetData()...)
	}
	if !bytes.Equal(got, before) {
		t.Fatalf("stream returned %d bytes that differ from the %d opened", len(got), len(before))
	}

	// Require a new read to see the replacement.
	n, version, err := readAtVersion(ctx, fileHandle, 0, make([]byte, 16))
	if err != nil {
		t.Fatal(err)
	}
	if n != 16 || bytes.Equal(version, first.GetVersion()) {
		t.Fatalf("read %d bytes at the replaced version", n)
	}
}

// TestFSHandleResourceReaddirStalledClient checks that a client that stops
// reading a directory listing does not stop uploads to the tree.
func TestFSHandleResourceReaddirStalledClient(t *testing.T) {
	// Start the filesystem resource testbed with two files.
	ctx, resClient, _, rootRes, cleanup := setupFSHandleResourceClient(t)
	defer cleanup()
	rootSvc, releaseRoot := openRootFileService(t, resClient)
	defer releaseRoot()
	uploadTreeFileViaResource(t, ctx, rootSvc, "a.txt", []byte("a"))
	uploadTreeFileViaResource(t, ctx, rootSvc, "b.txt", []byte("bb"))

	// Read one entry, then leave the server blocked on the next.
	streamCtx, streamCancel := context.WithCancel(ctx)
	defer streamCancel()
	strm := newStalledStream[*s4wave_unixfs.HandleReaddirResponse](streamCtx)
	done := make(chan error, 1)
	go func() { done <- rootRes.Readdir(&s4wave_unixfs.HandleReaddirRequest{}, strm) }()
	first, err := recvStalled(t, strm, done)
	if err != nil {
		t.Fatal(err)
	}

	// Add a file while the stream is stalled.
	uploadWhileStalled(t, ctx, rootSvc, "c.txt", []byte("ccc"))

	// Finish the listing and require the entries it opened, with their info.
	entries := []*s4wave_unixfs.DirEntry{first.GetEntry()}
	var ended bool
	for !ended {
		msg, err := recvStalled(t, strm, done)
		if err != nil {
			t.Fatal(err)
		}
		if ended = msg.GetDone(); !ended {
			entries = append(entries, msg.GetEntry())
		}
	}
	if names := extractEntryNames(entries); !slices.Equal(names, []string{"a.txt", "b.txt", "dest", "src"}) {
		t.Fatalf("listed %v, want a.txt, b.txt, dest and src", names)
	}
	if entries[0].GetSize() != 1 || entries[1].GetSize() != 2 {
		t.Fatalf("listed sizes %d and %d, want 1 and 2", entries[0].GetSize(), entries[1].GetSize())
	}
}
