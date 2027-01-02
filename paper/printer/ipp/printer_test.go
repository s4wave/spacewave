package paper_printer_ipp

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/discovery/dnssd"
	"github.com/s4wave/spacewave/paper"
	paper_printer "github.com/s4wave/spacewave/paper/printer"
)

// testUUID is the UUID of the test printer.
const testUUID = "e3248000-80ce-11db-8000-000000000001"

// fakeCUPS answers IPP requests as a CUPS server with one queue.
type fakeCUPS struct {
	// mtx guards the fields below it.
	mtx sync.Mutex
	// documents contains each printed document.
	documents []string
	// job contains the attributes of the last Print-Job request.
	job *Message
	// states are the job states still to report, the last one forever.
	states []int32
}

// ServeHTTP answers one IPP request.
func (f *fakeCUPS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Decode the request.
	body := bufio.NewReader(r.Body)
	request, err := ReadMessage(body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mtx.Lock()
	defer f.mtx.Unlock()

	// Answer with the attributes of the queue or its job.
	reply := newRequest(0)
	switch request.Code {
	case opCUPSGetPrinters, opGetPrinterAttributes:
		group := &Group{Tag: TagPrinter}
		group.Add("printer-name", Text(TagName, "Office"))
		group.Add("printer-info", Text(TagName, "Office Printer"))
		group.Add("device-uri", Text(TagURI, "dnssd://Front%20Office._ipp._tcp.local./?uuid="+strings.ToUpper(testUUID)))
		group.Add("printer-state", Integer(TagEnum, 3))
		group.Add("sides-supported", Text(TagKeyword, "one-sided"), Text(TagKeyword, "two-sided-long-edge"))
		group.Add("document-format-supported", Text(TagMimeType, "application/pdf"))
		reply.AddGroup(group)
	case opPrintJob, opGetJobAttributes:
		if request.Code == opPrintJob {
			document, _ := io.ReadAll(body)
			f.documents, f.job = append(f.documents, string(document)), request
		}
		group := &Group{Tag: TagJob}
		group.Add("job-id", Integer(TagInteger, 7))
		group.Add("job-state", Integer(TagEnum, f.states[0]))
		if len(f.states) > 1 {
			f.states = f.states[1:]
		}
		reply.AddGroup(group)
	}
	_, _ = w.Write(reply.Marshal())
}

// newDirectory serves fake as CUPS beside the given network services.
func newDirectory(t *testing.T, fake http.Handler, services ...*dnssd.Service) *Directory {
	t.Helper()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	directory := NewDirectory(server.Client(), server.Client(), server.URL)
	directory.browse = func(ctx context.Context, _ string, emit func([]*dnssd.Service) error) error {
		if err := emit(services); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}
	return directory
}

// TestDirectoryPrefersQueue verifies that a printer with a CUPS queue appears
// once, as the queue, beside a printer that has none.
func TestDirectoryPrefersQueue(t *testing.T) {
	// Announce the queue's printer and another.
	directory := newDirectory(t, &fakeCUPS{},
		&dnssd.Service{Instance: "Office", Host: "office.local", Port: 631, TXT: map[string]string{"uuid": testUUID, "rp": "ipp/print"}},
		&dnssd.Service{Instance: "Hall", Host: "hall.local", Port: 631, TXT: map[string]string{"rp": "ipp/print"}},
	)

	// Wait for both.
	done := errors.New("done")
	var ids []string
	err := directory.Watch(t.Context(), func(printers []paper_printer.Driver) error {
		ids = nil
		for _, printer := range printers {
			ids = append(ids, printer.ID())
		}
		if len(ids) < 2 {
			return nil
		}
		if queue := printers[0].(*Printer); !strings.HasSuffix(queue.endpoints[0], "/printers/Office") {
			t.Errorf("endpoint = %v, want the queue", queue.endpoints)
		}
		return done
	})
	if err != done || !slices.Equal(ids, []string{testUUID, "name/Hall"}) {
		t.Fatalf("ids = %v, err = %v", ids, err)
	}
}

// TestCUPSSocket verifies that the queues are found through the socket of a
// CUPS server whose TCP port refuses callers, as an idle one does.
func TestCUPSSocket(t *testing.T) {
	// Serve CUPS on a socket only. Its path must be short.
	dir, err := os.MkdirTemp("", "cups")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Skip("no unix sockets here")
	}
	server := &http.Server{Handler: &fakeCUPS{}, ReadHeaderTimeout: time.Second}
	defer server.Close()
	go func() { _ = server.Serve(listener) }()

	// Name a port where nothing listens.
	directory := newDirectory(t, &fakeCUPS{})
	directory.cupsClient = newSocketClient([]string{filepath.Join(dir, "missing"), socket})
	directory.cups = "http://localhost:1"
	if _, err := paper.Find(t.Context(), directory, testUUID); err != nil {
		t.Fatal(err)
	}
}

// TestPrint verifies the document and attributes of a job, that the driver
// reports each state once, and that it sends the document once.
func TestPrint(t *testing.T) {
	// Find the queue.
	fake := &fakeCUPS{states: []int32{3, 5, 5, 9}}
	printer, err := paper.Find(t.Context(), newDirectory(t, fake), testUUID)
	if err != nil {
		t.Fatal(err)
	}
	status := printer.ReadStatus(t.Context())
	if status.GetIdentity().GetName() != "Office Printer" || status.GetIdentity().GetUuid() != testUUID ||
		!status.GetTwoSided() || !status.Accepts("application/pdf") || status.Accepts("image/jpeg") {
		t.Fatalf("status = %v", status)
	}

	// Print two copies of two pages.
	job := &paper_printer.PrintJob{
		PrinterId: testUUID, Name: "Letter", DocumentFormat: "application/pdf", DocumentSize: 4,
		Settings: &paper_printer.PrintSettings{
			Copies: 2, Sides: paper_printer.Sides_SIDES_ONE, Scaling: paper_printer.Scaling_SCALING_ACTUAL_SIZE,
			Pages: []*paper_printer.PageRange{{First: 1, Last: 2}},
		},
	}
	var states []paper_printer.JobState
	err = printer.Print(t.Context(), job, strings.NewReader("%PDF"), func(progress *paper_printer.PrintProgress) error {
		states = append(states, progress.GetState())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []paper_printer.JobState{
		paper_printer.JobState_JOB_STATE_QUEUED, paper_printer.JobState_JOB_STATE_PRINTING, paper_printer.JobState_JOB_STATE_COMPLETED,
	}
	if !slices.Equal(states, want) || !slices.Equal(fake.documents, []string{"%PDF"}) {
		t.Fatalf("states = %v, documents = %q", states, fake.documents)
	}
	attributes := fake.job.Group(TagJob)
	if attributes.Int("copies") != 2 || attributes.String("sides") != "one-sided" || attributes.String("print-scaling") != "none" ||
		!slices.Equal(attributes.Get("page-ranges")[0].Data, Range(1, 2).Data) {
		t.Fatalf("job attributes = %v", attributes)
	}
}

// TestReadMessageRejectsDamage verifies that every shortened message fails
// instead of decoding as a shorter one.
func TestReadMessageRejectsDamage(t *testing.T) {
	message := newRequest(opGetPrinterAttributes)
	addRequested(message, printerAttributes)
	data := message.Marshal()
	for size := range data {
		if _, err := ReadMessage(bufio.NewReader(strings.NewReader(string(data[:size])))); err == nil {
			t.Fatalf("decoded %d of %d bytes", size, len(data))
		}
	}
}
