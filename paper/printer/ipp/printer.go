// Package paper_printer_ipp prints over the Internet Printing Protocol (RFC
// 8010 and 8011), which both network printers and CUPS speak.
//
// A network printer accepts only the formats it lists, which often leave out
// PDF. A CUPS queue on the Device converts PDF for its printer, so Directory
// prefers the queue of a printer that has both.
package paper_printer_ipp

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/paper"
	paper_printer "github.com/s4wave/spacewave/paper/printer"
)

// The IPP operations the driver uses (RFC 8011 section 5.4.15).
const (
	opPrintJob             = 0x0002
	opGetJobAttributes     = 0x0009
	opGetPrinterAttributes = 0x000b
	// opCUPSGetPrinters lists the queues of a CUPS server.
	opCUPSGetPrinters = 0x4002
)

// statusNotFound is the IPP status of a job or printer that does not exist.
const statusNotFound = 0x0406

const (
	// replyTime bounds one request for attributes.
	replyTime = 10 * time.Second
	// sendTime bounds sending one document, which a printer takes in as slowly
	// as it prints.
	sendTime = 30 * time.Minute
	// jobEvery is how often a running job is asked for its state, since IPP
	// printers push no events to a plain client.
	//
	//gostyle:timer external
	jobEvery = time.Second
	// maxJobMisses is how many requests in a row may go unanswered before a
	// running job counts as lost. A printer stops answering while it wakes.
	maxJobMisses = 30
)

// printerAttributes are the attributes a status is built from.
var printerAttributes = []string{
	"printer-name", "printer-info", "printer-location", "printer-make-and-model",
	"printer-state", "printer-state-message", "printer-state-reasons", "queued-job-count",
	"color-supported", "sides-supported", "document-format-supported",
	"media-supported", "media-default", "device-uri",
}

// Printer prints through one IPP printer or CUPS queue.
type Printer struct {
	// client sends the HTTP requests.
	client *http.Client
	// identity describes the printer until it reports its own attributes.
	identity *paper.Identity
	// endpoints contains the http URLs that reach the printer, tried in order.
	endpoints []string
	// uri is the printer-uri the printer knows itself by.
	uri string
}

// statusError is an IPP status that reports a failure.
type statusError struct {
	// code is the IPP status code.
	code uint16
	// message is the printer's explanation, or empty.
	message string
}

// Error returns the printer's explanation and the status code.
func (e *statusError) Error() string {
	message := e.message
	if message == "" {
		message = "the printer refused the request"
	}
	return message + " (IPP status 0x" + hex16(e.code) + ")"
}

// ID returns the printer's Identity ID.
func (p *Printer) ID() string {
	return p.identity.GetId()
}

// ReadStatus asks the printer for its attributes.
func (p *Printer) ReadStatus(ctx context.Context) *paper_printer.Printer {
	// Report a printer that does not answer under the name it announced.
	attributes, _, err := p.readAttributes(ctx)
	if err != nil {
		return &paper_printer.Printer{
			Identity: p.identity.CloneVT(),
			State:    paper.State_STATE_UNREACHABLE,
			Detail:   err.Error(),
		}
	}
	return newStatus(p.identity, attributes)
}

// Print sends the document in one Print-Job request and follows the job.
func (p *Printer) Print(
	ctx context.Context,
	job *paper_printer.PrintJob,
	document io.Reader,
	report func(*paper_printer.PrintProgress) error,
) error {
	// Find the address that answers now.
	_, endpoint, err := p.readAttributes(ctx)
	if err != nil {
		return err
	}

	// Send the job with its document to the endpoint that just answered. A
	// second try at another one could print the document twice, and stopping
	// halfway could print half of it.
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sendTime)
	defer cancel()
	request := p.newRequest(opPrintJob)
	addJob(request, job)
	reply, err := send(sendCtx, p.client, endpoint, request, document, int64(job.GetDocumentSize())) //nolint:gosec // validated range.
	if err != nil {
		return errors.Wrap(err, "send print job")
	}
	return p.followJob(ctx, reply.Group(TagJob), report)
}

// followJob reports each change of a job until it ends, starting with the
// attributes the printer accepted it with.
func (p *Printer) followJob(ctx context.Context, attributes *Group, report func(*paper_printer.PrintProgress) error) error {
	// Build the request that reads the job's state.
	id := attributes.Int("job-id")
	request := p.newRequest(opGetJobAttributes)
	request.Group(TagOperation).Add("job-id", Integer(TagInteger, id))
	addRequested(request, []string{"job-id", "job-state", "job-state-reasons", "job-printer-state-message"})

	// Report changes on each interval until the job reaches a final state.
	ticker := time.NewTicker(jobEvery) //gostyle:timer external
	defer ticker.Stop()
	var last *paper_printer.PrintProgress
	misses := 0
	for {
		progress := newProgress(id, attributes)
		if !progress.EqualVT(last) {
			if err := report(progress); err != nil {
				return err
			}
			last = progress
		}
		if progress.GetState().IsFinal() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}

		// Read the state again. A printer that forgot the job has finished it.
		reply, _, err := p.ask(ctx, request)
		var status *statusError
		switch {
		case err == nil:
			attributes, misses = reply.Group(TagJob), 0
		case errors.As(err, &status) && status.code == statusNotFound:
			return report(&paper_printer.PrintProgress{JobId: id, State: paper_printer.JobState_JOB_STATE_COMPLETED})
		default:
			if misses++; misses >= maxJobMisses {
				return errors.Wrap(err, "lost track of the print job")
			}
		}
	}
}

// readAttributes reads the printer's attributes and the endpoint that answered.
func (p *Printer) readAttributes(ctx context.Context) (*Group, string, error) {
	// Ask only for what a status shows.
	request := p.newRequest(opGetPrinterAttributes)
	addRequested(request, printerAttributes)
	reply, endpoint, err := p.ask(ctx, request)
	if err != nil {
		return nil, "", err
	}
	return reply.Group(TagPrinter), endpoint, nil
}

// newRequest starts a request addressed to this printer.
func (p *Printer) newRequest(operation uint16) *Message {
	// Name the printer and who asks, as every operation on a printer must.
	request := newRequest(operation)
	attributes := request.Group(TagOperation)
	attributes.Add("printer-uri", Text(TagURI, p.uri))
	attributes.Add("requesting-user-name", Text(TagName, "spacewave"))
	return request
}

// ask sends a request that carries no document to each endpoint until one
// answers, and returns the reply with that endpoint.
func (p *Printer) ask(ctx context.Context, request *Message) (*Message, string, error) {
	// Bound the wait at each address, since a sleeping printer accepts a
	// request and never replies.
	lastErr := errors.New("the printer has no address")
	for _, endpoint := range p.endpoints {
		tryCtx, cancel := context.WithTimeout(ctx, replyTime)
		reply, err := send(tryCtx, p.client, endpoint, request, nil, 0)
		cancel()
		var status *statusError
		if err == nil || errors.As(err, &status) {
			return reply, endpoint, err
		}
		lastErr = err
	}
	return nil, "", lastErr
}

// send posts a request to endpoint, with a document of size bytes unless it is
// nil, and returns the reply. A failed IPP status is a *statusError.
func send(ctx context.Context, client *http.Client, endpoint string, request *Message, document io.Reader, size int64) (*Message, error) {
	// Build the body with its exact length, since some printers refuse a
	// chunked one.
	head := request.Marshal()
	body := io.Reader(bytes.NewReader(head))
	if document != nil {
		body = io.MultiReader(body, document)
	}
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return nil, err
	}
	post.ContentLength = int64(len(head)) + size
	post.Header.Set("Content-Type", "application/ipp")

	// Send it and decode the attributes of the reply.
	reply, err := client.Do(post)
	if err != nil {
		return nil, err
	}
	defer reply.Body.Close()
	if reply.StatusCode != http.StatusOK {
		return nil, errors.Errorf("the printer answered HTTP %s", reply.Status)
	}
	message, err := ReadMessage(bufio.NewReader(reply.Body))
	if err != nil {
		return nil, err
	}
	if message.Code >= 0x0100 {
		return nil, &statusError{code: message.Code, message: message.Group(TagOperation).String("status-message")}
	}
	return message, nil
}

// newRequest starts a request with the attributes every operation begins with.
func newRequest(operation uint16) *Message {
	group := &Group{Tag: TagOperation}
	group.Add("attributes-charset", Text(TagCharset, "utf-8"))
	group.Add("attributes-natural-language", Text(TagLanguage, "en"))
	return &Message{Code: operation, RequestID: 1, Groups: []*Group{group}}
}

// addRequested limits the reply to the named attributes.
func addRequested(request *Message, names []string) {
	values := make([]Value, 0, len(names))
	for _, name := range names {
		values = append(values, Text(TagKeyword, name))
	}
	request.Group(TagOperation).Add("requested-attributes", values...)
}

// addJob adds a job's name, format and settings to a Print-Job request. It
// leaves out each setting the caller left to the printer.
func addJob(request *Message, job *paper_printer.PrintJob) {
	// Describe the document.
	operation := request.Group(TagOperation)
	if name := job.GetName(); name != "" {
		operation.Add("job-name", Text(TagName, name))
	}
	operation.Add("document-format", Text(TagMimeType, job.GetDocumentFormat()))

	// Translate the settings to job attributes.
	settings := job.GetSettings()
	group := &Group{Tag: TagJob}
	if copies := settings.GetCopies(); copies > 1 {
		group.Add("copies", Integer(TagInteger, int32(copies))) //nolint:gosec // validated range.
	}
	if media := settings.GetMedia(); media != "" {
		group.Add("media", Text(TagKeyword, media))
	}
	if settings.GetMonochrome() {
		group.Add("print-color-mode", Text(TagKeyword, "monochrome"))
	}

	// Name the sides and scaling by their registered keywords.
	switch settings.GetSides() {
	case paper_printer.Sides_SIDES_ONE:
		group.Add("sides", Text(TagKeyword, "one-sided"))
	case paper_printer.Sides_SIDES_TWO_LONG_EDGE:
		group.Add("sides", Text(TagKeyword, "two-sided-long-edge"))
	case paper_printer.Sides_SIDES_TWO_SHORT_EDGE:
		group.Add("sides", Text(TagKeyword, "two-sided-short-edge"))
	}
	switch settings.GetScaling() {
	case paper_printer.Scaling_SCALING_ACTUAL_SIZE:
		group.Add("print-scaling", Text(TagKeyword, "none"))
	case paper_printer.Scaling_SCALING_FIT:
		group.Add("print-scaling", Text(TagKeyword, "fit"))
	}

	// List the pages, and send no empty group.
	if pages := settings.GetPages(); len(pages) != 0 {
		ranges := make([]Value, 0, len(pages))
		for _, r := range pages {
			ranges = append(ranges, Range(int32(r.GetFirst()), int32(r.GetLast()))) //nolint:gosec // page numbers fit.
		}
		group.Add("page-ranges", ranges...)
	}
	if len(group.attributes) != 0 {
		request.AddGroup(group)
	}
}

// newStatus translates a printer's attributes. The announced identity fills in
// what the printer leaves out.
func newStatus(announced *paper.Identity, attributes *Group) *paper_printer.Printer {
	sides := attributes.Strings("sides-supported")
	return &paper_printer.Printer{
		Identity: &paper.Identity{
			Id:           announced.GetId(),
			Uuid:         announced.GetUuid(),
			Name:         cmp.Or(attributes.String("printer-info"), announced.GetName()),
			MakeAndModel: cmp.Or(attributes.String("printer-make-and-model"), announced.GetMakeAndModel()),
			Location:     cmp.Or(attributes.String("printer-location"), announced.GetLocation()),
		},
		State:           newState(attributes.Int("printer-state")),
		Detail:          newDetail(attributes, "printer-state-message", "printer-state-reasons"),
		QueuedJobs:      uint32(max(attributes.Int("queued-job-count"), 0)), //nolint:gosec // not negative.
		Color:           attributes.Bool("color-supported"),
		TwoSided:        slices.Contains(sides, "two-sided-long-edge"),
		DocumentFormats: attributes.Strings("document-format-supported"),
		Media:           attributes.Strings("media-supported"),
		DefaultMedia:    attributes.String("media-default"),
	}
}

// newState translates a printer-state enum (RFC 8011 section 5.4.11).
func newState(state int32) paper.State {
	switch state {
	case 3:
		return paper.State_STATE_IDLE
	case 4:
		return paper.State_STATE_BUSY
	case 5:
		return paper.State_STATE_STOPPED
	default:
		return paper.State_STATE_UNKNOWN
	}
}

// newProgress translates a job's attributes (RFC 8011 section 5.3.7).
func newProgress(id int32, attributes *Group) *paper_printer.PrintProgress {
	progress := &paper_printer.PrintProgress{
		JobId:  id,
		Detail: newDetail(attributes, "job-printer-state-message", "job-state-reasons"),
	}
	switch attributes.Int("job-state") {
	case 3:
		progress.State = paper_printer.JobState_JOB_STATE_QUEUED
	case 5:
		progress.State = paper_printer.JobState_JOB_STATE_PRINTING
	case 4, 6:
		progress.State = paper_printer.JobState_JOB_STATE_STOPPED
	case 7:
		progress.State = paper_printer.JobState_JOB_STATE_CANCELED
	case 8:
		progress.State = paper_printer.JobState_JOB_STATE_FAILED
	case 9:
		progress.State = paper_printer.JobState_JOB_STATE_COMPLETED
	}
	return progress
}

// newDetail returns the message attribute, or else the reason keywords as
// words, such as "media empty". It is empty when nothing is wrong.
func newDetail(attributes *Group, message, reasons string) string {
	if text := attributes.String(message); text != "" {
		return text
	}
	words := attributes.Strings(reasons)
	words = slices.DeleteFunc(words, func(reason string) bool {
		return reason == "none" || strings.HasSuffix(reason, "-successfully") || reason == "job-printing"
	})
	return strings.ReplaceAll(strings.Join(words, ", "), "-", " ")
}

// hex16 formats a status code as four hex digits.
func hex16(code uint16) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[code>>12], digits[code>>8&15], digits[code>>4&15], digits[code&15]})
}

// _ is a type assertion.
var _ paper_printer.Driver = (*Printer)(nil)
