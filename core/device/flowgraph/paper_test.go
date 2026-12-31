//go:build !js

package device_flowgraph

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	core_paper "github.com/s4wave/spacewave/core/paper"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/net/transport/inproc"
	"github.com/s4wave/spacewave/paper"
	paper_printer "github.com/s4wave/spacewave/paper/printer"
	paper_scanner "github.com/s4wave/spacewave/paper/scanner"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_nodetype "github.com/s4wave/spacewave/sdk/flowgraph/nodetype"
	s4wave_paper "github.com/s4wave/spacewave/sdk/paper"
	"github.com/sirupsen/logrus"
)

const (
	// testPrinterKey is the Printer object of the paper test.
	testPrinterKey = "printer/office"
	// testPrinterUUID is the UUID both Devices see.
	testPrinterUUID = "e3248000-80ce-11db-8000-000000000001"
)

// fakePrinter is the test printer as one Device reaches it.
type fakePrinter struct {
	// mtx guards the fields below it.
	mtx sync.Mutex
	// missing makes the Device's network lose the printer.
	missing bool
	// printErr fails a job after the Device took it.
	printErr error
	// documents contains each document that reached the printer.
	documents []string
}

// ID returns the UUID of the printer.
func (p *fakePrinter) ID() string { return testPrinterUUID }

// ReadStatus reports an idle printer that takes PDF.
func (p *fakePrinter) ReadStatus(context.Context) *paper_printer.Printer {
	return &paper_printer.Printer{
		Identity:        &paper.Identity{Id: testPrinterUUID, Uuid: testPrinterUUID, Name: "Office"},
		State:           paper.State_STATE_IDLE,
		DocumentFormats: []string{"application/pdf"},
	}
}

// Print keeps the document and completes the job.
func (p *fakePrinter) Print(_ context.Context, _ *paper_printer.PrintJob, document io.Reader, report func(*paper_printer.PrintProgress) error) error {
	data, err := io.ReadAll(document)
	if err != nil {
		return err
	}
	p.mtx.Lock()
	p.documents = append(p.documents, string(data))
	err = p.printErr
	p.mtx.Unlock()
	if err != nil {
		return err
	}
	return report(&paper_printer.PrintProgress{JobId: 1, State: paper_printer.JobState_JOB_STATE_COMPLETED})
}

// Watch reports the printer until ctx ends, or nothing while it is missing.
func (p *fakePrinter) Watch(ctx context.Context, emit func([]paper_printer.Driver) error) error {
	p.mtx.Lock()
	missing := p.missing
	p.mtx.Unlock()
	if !missing {
		if err := emit([]paper_printer.Driver{p}); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

// set changes how the printer behaves for later calls.
func (p *fakePrinter) set(missing bool, printErr error) {
	p.mtx.Lock()
	defer p.mtx.Unlock()
	p.missing, p.printErr = missing, printErr
}

// count returns how many documents reached the printer through this Device.
func (p *fakePrinter) count() int {
	p.mtx.Lock()
	defer p.mtx.Unlock()
	return len(p.documents)
}

// noScanners is a network without scanners.
type noScanners struct{}

// Watch reports nothing until ctx ends.
func (noScanners) Watch(ctx context.Context, _ func([]paper_scanner.Driver) error) error {
	<-ctx.Done()
	return ctx.Err()
}

// TestPrinterPaths adds a printer through one of two Devices that reach it. The
// other Device must record its own Connection. A job must take one path, move
// to the other while nothing was sent, and never print twice.
func TestPrinterPaths(t *testing.T) {
	// Seed two Devices that may share printers.
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	tb := world_testbed.MustDefault(t, ctx)
	stateRoot := t.TempDir()
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{NodeTypeId: []string{s4wave_flowgraph.PaperNodeTypeID}}); err != nil {
		t.Fatal(err)
	}
	policy, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	releaseTypes, err := tb.Bus.AddController(ctx, flowgraph_nodetype.NewController(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseTypes()

	// Run the viewer, and each Device with its own view of the printer.
	network := inproc.NewNetwork()
	viewer, viewerBus := newPluginPortPeer(t, ctx, le, network)
	outsider, outsiderBus := newPluginPortPeer(t, ctx, le, network)
	printers := map[string]*fakePrinter{testSelfKey: {}, testOtherKey: {}}
	devices := make(map[string]string, len(printers))
	for key, printer := range printers {
		sessionKey, peerID := newSessionPeer(t)
		devices[key] = peerID
		runDeviceSession(t, ctx, le, tb.Bus, sessionKey, network, viewer.GetPeerID().String(),
			func(b bus.Bus) controller.Factory { return core_paper.NewDirectoryFactory(b, printer, noScanners{}) })
	}
	seedFlowgraph(t, ctx, tb.Engine, devices)

	// Run a Reconciler for each Device until the test ends.
	runCtx, stop := context.WithCancel(ctx)
	var reconcilers sync.WaitGroup
	defer func() { stop(); reconcilers.Wait() }()
	for key, peerID := range devices {
		reconcilers.Go(func() {
			hold := func() func() { return func() {} }
			_ = NewReconciler(le, tb.Bus, tb.Engine, tb.EngineID, testSpaceID, policy, NewForgeWorkerWatch(), key, peerID, hold).Run(runCtx)
		})
	}

	// Place a paper node on each Device, and add the printer through one.
	commit(t, ctx, tb.Engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"paper-self":  {TypeId: s4wave_flowgraph.PaperNodeTypeID},
				"paper-other": {TypeId: s4wave_flowgraph.PaperNodeTypeID},
			},
			SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{
				"paper-self":  {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
				"paper-other": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testOtherKey)}},
			},
		})
		if err != nil {
			return err
		}
		_, _, err = tx.ApplyWorldOp(ctx, &s4wave_paper.CreatePrinterOp{
			ObjectKey: testPrinterKey, Name: "Office", Uuid: testPrinterUUID,
			DeviceObjectKey: testSelfKey, EquipmentId: testPrinterUUID, Timestamp: timestamppb.Now(),
		}, "")
		return err
	})

	// Wait until both paths are ready, which needs the other Device's own
	// Connection.
	client := newPrinterClient(viewerBus, tb.WorldState, viewer)
	paths := waitPrinterPaths(t, ctx, client, func(paths []*s4wave_paper.PrinterPath) bool {
		return len(paths) == 2 && paths[1].GetStatus().GetState() == paper.State_STATE_IDLE
	})
	for _, path := range paths {
		if path.GetPath().GetDevice().GetState() != s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_ONLINE {
			t.Fatalf("path = %v, want an online Device", path)
		}
	}
	best := printers[strings.TrimPrefix(paths[0].GetPath().GetConnectionObjectKey(), testPrinterKey+"/connection/")]
	next := printers[strings.TrimPrefix(paths[1].GetPath().GetConnectionObjectKey(), testPrinterKey+"/connection/")]

	// Print over the best path.
	if err := printDocument(ctx, client, "%PDF first"); err != nil {
		t.Fatal(err)
	}
	if best.count() != 1 || next.count() != 0 {
		t.Fatalf("documents = %d and %d, want the best path only", best.count(), next.count())
	}

	// End a document early, as a file that shrank does. Nothing may print.
	if err := sendDocument(ctx, client, "%PDF short", 100); err == nil || ctx.Err() != nil {
		t.Fatalf("a short document gave %v, want a prompt error", err)
	}
	if best.count() != 1 || next.count() != 0 {
		t.Fatalf("documents = %d and %d, want no short document", best.count(), next.count())
	}

	// Take the printer off the best Device's network. The job moves over.
	best.set(true, nil)
	if err := printDocument(ctx, client, "%PDF second"); err != nil {
		t.Fatal(err)
	}
	if best.count() != 1 || next.count() != 1 {
		t.Fatalf("documents = %d and %d, want the second on the other path", best.count(), next.count())
	}

	// Fail both printers after they took the document. The job must not move.
	jam := errors.New("paper jam")
	best.set(false, jam)
	next.set(false, jam)
	before := best.count() + next.count()
	if err := printDocument(ctx, client, "%PDF third"); err == nil {
		t.Fatal("a failed job reported success")
	}
	if printed := best.count() + next.count() - before; printed != 1 {
		t.Fatalf("a failed job reached a printer %d times, want once", printed)
	}

	// A peer from another account reaches no printer.
	refused := newPrinterClient(outsiderBus, tb.WorldState, outsider)
	before = best.count() + next.count()
	if err := printDocument(ctx, refused, "%PDF outsider"); err == nil || best.count()+next.count() != before {
		t.Fatalf("outsider printed, err = %v", err)
	}
}

// newPrinterClient opens the Printer object as one viewer's Session.
func newPrinterClient(b bus.Bus, ws world.WorldState, viewer *transport.SessionTransport) s4wave_paper.SRPCPrinterResourceServiceClient {
	resource := s4wave_paper.NewPrinterResource(b, ws, viewer.GetPeerID(), testPrinterKey, &s4wave_paper.Printer{Name: "Office"})
	return s4wave_paper.NewSRPCPrinterResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(resource.GetMux()))))
}

// waitPrinterPaths watches the printer until ready accepts its paths.
func waitPrinterPaths(
	t *testing.T,
	ctx context.Context,
	client s4wave_paper.SRPCPrinterResourceServiceClient,
	ready func([]*s4wave_paper.PrinterPath) bool,
) []*s4wave_paper.PrinterPath {
	t.Helper()
	watch, err := client.WatchPrinter(ctx, &s4wave_paper.WatchPrinterRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Close()
	var last *s4wave_paper.WatchPrinterResponse
	for {
		response, err := watch.Recv()
		if err != nil {
			t.Fatalf("paths never satisfied the check, last read %v: %v", last, err)
		}
		if last = response; ready(response.GetPaths()) {
			return response.GetPaths()
		}
	}
}

// printDocument prints a whole document and waits for the job to end.
func printDocument(ctx context.Context, client s4wave_paper.SRPCPrinterResourceServiceClient, document string) error {
	return sendDocument(ctx, client, document, uint64(len(document)))
}

// sendDocument offers a document of size bytes, sends document in two parts and
// waits for the job to end. It sends nothing before a Device is ready.
func sendDocument(ctx context.Context, client s4wave_paper.SRPCPrinterResourceServiceClient, document string, size uint64) error {
	// Offer the job.
	call, err := client.Print(ctx)
	if err != nil {
		return err
	}
	defer call.Close()
	if err := call.Send(&paper_printer.PrintRequest{Body: &paper_printer.PrintRequest_Job{Job: &paper_printer.PrintJob{
		Name: "Test", DocumentFormat: "application/pdf", DocumentSize: size,
	}}}); err != nil {
		return err
	}
	if ready, err := call.Recv(); err != nil || ready.GetState() != paper_printer.JobState_JOB_STATE_READY {
		return errors.Errorf("first report = %v, err = %v, want ready", ready, err)
	}

	// Send the document and wait for the printer to finish.
	for _, part := range []string{document[:4], document[4:]} {
		if err := call.Send(&paper_printer.PrintRequest{Body: &paper_printer.PrintRequest_Data{Data: []byte(part)}}); err != nil {
			return err
		}
	}
	if err := call.CloseSend(); err != nil {
		return err
	}
	for {
		progress, err := call.Recv()
		if err != nil {
			return err
		}
		if progress.GetState() == paper_printer.JobState_JOB_STATE_COMPLETED {
			return nil
		}
	}
}
