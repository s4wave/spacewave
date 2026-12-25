package resource_unixfs

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block/blob"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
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

// pacedUpload is the server side of an UploadFile whose client the test paces.
type pacedUpload struct {
	srpc.Stream
	ctx context.Context
	// waiting receives a value each time the server asks for a message.
	waiting chan struct{}
	// msgs carries the messages. Closing msgs ends the upload.
	msgs chan *s4wave_unixfs.HandleUploadFileRequest
}

// Context returns the context of the call.
func (s *pacedUpload) Context() context.Context {
	return s.ctx
}

// Recv tells the test the server is waiting, then returns the next message.
func (s *pacedUpload) Recv() (*s4wave_unixfs.HandleUploadFileRequest, error) {
	// Report that the server consumed every earlier message.
	select {
	case s.waiting <- struct{}{}:
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}

	// Wait for the next message or the end of the upload.
	select {
	case msg, ok := <-s.msgs:
		if !ok {
			return nil, io.EOF
		}
		return msg, nil
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}

// RecvTo is not used by the server.
func (s *pacedUpload) RecvTo(*s4wave_unixfs.HandleUploadFileRequest) error {
	return errors.New("unexpected RecvTo")
}

// startPacedUpload starts an upload and returns once the server consumed data
// and is waiting for more. done receives the result of the upload.
func startPacedUpload(
	t *testing.T,
	ctx context.Context,
	res *FSHandleResource,
	name string,
	size int,
	data []byte,
) (strm *pacedUpload, done <-chan error) {
	// Start the server side of the upload.
	t.Helper()
	strm = &pacedUpload{
		ctx:     ctx,
		waiting: make(chan struct{}),
		msgs:    make(chan *s4wave_unixfs.HandleUploadFileRequest),
	}
	result := make(chan error, 1)
	go func() {
		_, err := res.UploadFile(strm)
		result <- err
	}()

	// Send the first part of the content and wait for the server to want more.
	<-strm.waiting
	strm.msgs <- &s4wave_unixfs.HandleUploadFileRequest{
		Name:      name,
		TotalSize: int64(size),
		Mode:      0o640,
		Data:      data,
	}
	<-strm.waiting
	return strm, result
}

// TestFSHandleResourceUploadFileStalledClient checks that a client that stops
// partway through an upload does not stop other writers, and that the upload
// publishes the complete file on top of their changes.
func TestFSHandleResourceUploadFileStalledClient(t *testing.T) {
	// Start an upload that stalls after its first bytes.
	ctx, _, rootHandle, rootRes, cleanup := setupFSHandleResourceClient(t)
	defer cleanup()
	uploadCtx, uploadCancel := context.WithCancel(ctx)
	defer uploadCancel()
	data := uploadTestPatternBytes(50000)
	strm, done := startPacedUpload(t, uploadCtx, rootRes, "stalled.bin", len(data), data[:20000])

	// Write to the same tree. End the stalled upload if the write cannot.
	mknod := make(chan error, 1)
	go func() {
		_, err := rootRes.Mknod(ctx, &s4wave_unixfs.HandleMknodRequest{
			Names: []string{"other"}, NodeType: s4wave_unixfs.MknodType_MKNOD_TYPE_DIR,
		})
		mknod <- err
	}()
	select {
	case err := <-mknod:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		uploadCancel()
		<-mknod
		t.Fatal("a stalled upload blocked another writer")
	}

	// The unfinished file is not visible.
	if _, err := rootHandle.Lookup(ctx, "stalled.bin"); !errors.Is(err, unixfs_errors.ErrNotExist) {
		t.Fatalf("lookup of the unfinished file returned %v", err)
	}

	// Finish the upload and read the file and the other writer's entry.
	strm.msgs <- &s4wave_unixfs.HandleUploadFileRequest{Data: data[20000:]}
	<-strm.waiting
	close(strm.msgs)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	fileHandle, err := rootHandle.Lookup(ctx, "stalled.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer fileHandle.Release()
	got := make([]byte, len(data))
	if n, err := fileHandle.ReadAt(ctx, 0, got); err != nil || int(n) != len(data) || !bytes.Equal(got, data) {
		t.Fatalf("read %d bytes with error %v, want the %d uploaded", n, err, len(data))
	}
	info, err := fileHandle.GetFileInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("file mode is %v, want 0640", info.Mode().Perm())
	}
	other, err := rootHandle.Lookup(ctx, "other")
	if err != nil {
		t.Fatal(err)
	}
	other.Release()
}

// TestFSHandleResourceUploadFileKeepsTakenName checks that an upload does not
// replace a file another writer created while the client was sending.
func TestFSHandleResourceUploadFileKeepsTakenName(t *testing.T) {
	// Start an upload and create a file of the same name before it ends.
	ctx, resClient, rootHandle, rootRes, cleanup := setupFSHandleResourceClient(t)
	defer cleanup()
	rootSvc, releaseRoot := openRootFileService(t, resClient)
	defer releaseRoot()
	strm, done := startPacedUpload(t, ctx, rootRes, "taken.txt", 4, []byte("mine"))
	uploadWhileStalled(t, ctx, rootSvc, "taken.txt", []byte("theirs"))

	// The upload is refused and the other writer's file is intact.
	close(strm.msgs)
	if err := <-done; !errors.Is(err, unixfs_errors.ErrExist) {
		t.Fatalf("upload onto a taken name returned %v, want ErrExist", err)
	}
	fileHandle, err := rootHandle.Lookup(ctx, "taken.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer fileHandle.Release()
	got := make([]byte, 6)
	if _, err := fileHandle.ReadAt(ctx, 0, got); err != nil && err != io.EOF {
		t.Fatal(err)
	}
	if string(got) != "theirs" {
		t.Fatalf("the taken file holds %q", got)
	}
}

// TestFSHandleResourceUploadFilePublishesNothingOnError checks that an upload
// that sends more than it declared leaves no file behind.
func TestFSHandleResourceUploadFilePublishesNothingOnError(t *testing.T) {
	// Send the declared content, then more.
	ctx, _, rootHandle, rootRes, cleanup := setupFSHandleResourceClient(t)
	defer cleanup()
	strm, done := startPacedUpload(t, ctx, rootRes, "long.txt", 4, []byte("four"))
	strm.msgs <- &s4wave_unixfs.HandleUploadFileRequest{Data: []byte("extra")}
	if err := <-done; err == nil {
		t.Fatal("expected data past total_size to fail")
	}

	// The refused upload left no file.
	if _, err := rootHandle.Lookup(ctx, "long.txt"); !errors.Is(err, unixfs_errors.ErrNotExist) {
		t.Fatalf("lookup after a refused upload returned %v", err)
	}
}

// TestFSHandleResourceBarrierWaitersEndWithTheirCalls checks that a call that
// waits behind a commit returns when the client cancels the call.
func TestFSHandleResourceBarrierWaitersEndWithTheirCalls(t *testing.T) {
	// Hold both barriers, as a commit in progress does.
	ctx, _, _, rootRes, cleanup := setupFSHandleResourceClient(t)
	defer cleanup()
	releaseTree, err := rootRes.lockTree(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseTree()

	// Start a read and a write, then cancel them.
	callCtx, callCancel := context.WithCancel(ctx)
	results := make(chan error, 2)
	go func() {
		_, err := rootRes.GetFileInfo(callCtx, &s4wave_unixfs.HandleGetFileInfoRequest{})
		results <- err
	}()
	go func() {
		_, err := rootRes.Remove(callCtx, &s4wave_unixfs.HandleRemoveRequest{Names: []string{"src"}})
		results <- err
	}()
	callCancel()
	for range 2 {
		select {
		case err := <-results:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("a canceled call returned %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a canceled call still waits for the barrier")
		}
	}
}

// TestFSHandleResourceUploadFileRefusesShortContent checks that an upload that
// ends before its declared size leaves no file behind. The size is past the
// limit of a raw blob, whose reader alone would notice the missing bytes.
func TestFSHandleResourceUploadFileRefusesShortContent(t *testing.T) {
	for _, detached := range []bool{false, true} {
		t.Run("detached="+strconv.FormatBool(detached), func(t *testing.T) {
			// Upload to the World filesystem, or to its handle without the World.
			ctx, _, rootHandle, rootRes, cleanup := setupFSHandleResourceClient(t)
			defer cleanup()
			if detached {
				rootRes = NewFSHandleResource(rootHandle)
			}

			// End the upload partway through the declared content.
			size := int(blob.DefRawHighWaterMark) + 100000
			strm, done := startPacedUpload(t, ctx, rootRes, "short.bin", size, uploadTestPatternBytes(50000))
			close(strm.msgs)
			if err := waitUpload(t, done); err == nil {
				t.Error("a short upload succeeded")
			}

			// The refused upload left no file.
			if _, err := rootHandle.Lookup(ctx, "short.bin"); !errors.Is(err, unixfs_errors.ErrNotExist) {
				t.Fatalf("lookup after a short upload returned %v", err)
			}
		})
	}
}

// waitUpload returns the result of an upload, which must end.
func waitUpload(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the upload did not end")
		return nil
	}
}
