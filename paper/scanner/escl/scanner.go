// Package paper_scanner_escl scans over eSCL, the HTTP protocol behind AirScan
// and Mopria. The scanner needs no driver.
package paper_scanner_escl

import (
	"bytes"
	"context"
	"encoding/xml"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/paper"
	paper_scanner "github.com/s4wave/spacewave/paper/scanner"
)

const (
	// replyTime bounds one request for a scanner's description.
	replyTime = 10 * time.Second
	// pageTime bounds the wait for one page, including the scan itself.
	pageTime = 90 * time.Second
	// busyTime is how long a scan waits for a busy scanner.
	busyTime = 30 * time.Second
	// retryEvery is how often a busy scanner is asked again, since eSCL has no
	// events.
	//
	//gostyle:timer external
	retryEvery = time.Second
	// maxPageBytes bounds one JPEG page.
	maxPageBytes = 256 << 20
	// maxDocumentBytes bounds a scanner's XML answer.
	maxDocumentBytes = 1 << 20
	// sizeTolerance is how far a page may differ from the requested size, in
	// 1/300 inch: 0.3 inch.
	sizeTolerance = 90
)

// versionPattern matches the eSCL version a request may repeat.
var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+$`)

// errNoPage reports that a job ended without a page.
var errNoPage = errors.New("the scanner returned no page: check the paper, press Stop on the scanner and try again")

// Scanner scans on one eSCL scanner.
type Scanner struct {
	// client sends the HTTP requests.
	client *http.Client
	// identity is how the scanner announced itself.
	identity *paper.Identity
	// roots contains the URLs of the eSCL root, tried in order, each without a
	// trailing slash.
	roots []string
}

// httpError is an HTTP status that reports a failure.
type httpError struct {
	// code is the HTTP status code.
	code int
}

// Error returns the status in words.
func (e *httpError) Error() string {
	return "the scanner answered HTTP " + strconv.Itoa(e.code) + " " + http.StatusText(e.code)
}

// ID returns the scanner's Identity ID.
func (s *Scanner) ID() string {
	return s.identity.GetId()
}

// ReadStatus asks the scanner for its capabilities and state.
func (s *Scanner) ReadStatus(ctx context.Context) *paper_scanner.Scanner {
	// Describe the scanner from its announcement until it answers.
	status := &paper_scanner.Scanner{
		Identity: s.identity.CloneVT(),
		State:    paper.State_STATE_UNREACHABLE,
	}
	root, caps, err := s.readCapabilities(ctx)
	if err != nil {
		status.Detail = err.Error()
		return status
	}
	if caps.MakeAndModel != "" {
		status.Identity.MakeAndModel = caps.MakeAndModel
	}
	status.Sources = caps.sources()

	// Read what it is doing now.
	var current scannerStatus
	if err := s.readDocument(ctx, root+"/ScannerStatus", &current); err != nil {
		status.Detail = err.Error()
		return status
	}
	status.State = newState(current.State)
	status.FeederLoaded = current.AdfState == "ScannerAdfLoaded"
	return status
}

// Scan runs one job and emits its pages. A job that ends without a page runs
// once more, because some scanners drop the first job after waking up.
func (s *Scanner) Scan(ctx context.Context, settings *paper_scanner.ScanSettings, emit func(*paper_scanner.Page, []byte) error) error {
	// Fit the request to what the source can do.
	root, caps, err := s.readCapabilities(ctx)
	if err != nil {
		return err
	}
	job, err := newJob(s.client, root, caps, settings)
	if err != nil {
		return err
	}

	// Run the job, and again if it had no page.
	err = job.run(ctx, emit)
	if err == errNoPage && settings.GetSource() == paper_scanner.Source_SOURCE_GLASS {
		err = job.run(ctx, emit)
	}
	return err
}

// readCapabilities reads the scanner's abilities from the first root that
// answers, and returns that root.
func (s *Scanner) readCapabilities(ctx context.Context) (string, *capabilities, error) {
	// Stop at the first address that answers.
	lastErr := errors.New("the scanner has no address")
	for _, root := range s.roots {
		caps := &capabilities{}
		if lastErr = s.readDocument(ctx, root+"/ScannerCapabilities", caps); lastErr == nil {
			return root, caps, nil
		}
	}
	return "", nil, lastErr
}

// readDocument reads one XML document into out.
func (s *Scanner) readDocument(ctx context.Context, address string, out any) error {
	// Bound the wait at this address.
	ctx, cancel := context.WithTimeout(ctx, replyTime)
	defer cancel()
	data, _, err := do(ctx, s.client, http.MethodGet, address, "", maxDocumentBytes)
	if err != nil {
		return err
	}
	return errors.Wrap(xml.Unmarshal(data, out), "read the scanner's answer")
}

// job is one scan request, which may run more than once.
type job struct {
	// client sends the HTTP requests.
	client *http.Client
	// root is the eSCL root the scanner answered on.
	root string
	// settings are the complete settings.
	settings *paper_scanner.ScanSettings
	// body is the ScanSettings document.
	body string
	// width and height are the requested area in 1/300 inch.
	width, height uint32
}

// newJob checks the settings against the scanner's abilities.
func newJob(client *http.Client, root string, caps *capabilities, settings *paper_scanner.ScanSettings) (*job, error) {
	// Require the source, and that it has the resolution and color.
	input := caps.source(settings.GetSource())
	if input == nil {
		return nil, errors.New("the scanner does not have that source: scan from the glass or the feeder it has")
	}
	source := input.abilities(settings.GetSource())
	settings = settings.WithDefaults(source)
	if !slices.Contains(source.GetResolutions(), settings.GetResolution()) {
		return nil, errors.Errorf("the scanner does not scan at %d dpi: it supports %v", settings.GetResolution(), source.GetResolutions())
	}
	if !slices.Contains(source.GetColorModes(), settings.GetColorMode()) {
		return nil, errors.New("the scanner does not support the color mode")
	}

	// Cut the area to the source, and repeat the scanner's own version.
	width := min(fromPWG(settings.GetSize().GetWidth()), input.MaxWidth)
	height := min(fromPWG(settings.GetSize().GetHeight()), input.MaxHeight)
	version := caps.Version
	if !versionPattern.MatchString(version) {
		version = "2.0"
	}
	return &job{
		client: client, root: root, settings: settings,
		body: marshalSettings(version, settings, width, height), width: width, height: height,
	}, nil
}

// run starts the job and emits its pages. It cancels the job on the scanner
// when it fails, so the scanner accepts the next one.
func (j *job) run(ctx context.Context, emit func(*paper_scanner.Page, []byte) error) (rerr error) {
	// Start the job.
	address, err := j.start(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if rerr != nil {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), replyTime)
			defer cancel()
			_, _, _ = do(ctx, j.client, http.MethodDelete, address, "", maxDocumentBytes)
		}
	}()

	// Read pages until the scanner says there are no more. Asking past the last
	// page also closes the job: until then the scanner refuses the next one.
	for pages := 0; ; pages++ {
		data, err := j.nextPage(ctx, address)
		if err != nil {
			return err
		}
		if data == nil && pages == 0 {
			return errNoPage
		}
		if data == nil || (pages == 1 && j.settings.GetSource() == paper_scanner.Source_SOURCE_GLASS) {
			return nil
		}
		page, err := j.describePage(data)
		if err != nil {
			return err
		}
		if err := emit(page, data); err != nil {
			return err
		}
	}
}

// start posts the job and returns its URL, waiting while the scanner is busy.
func (j *job) start(ctx context.Context) (string, error) {
	// Post until the scanner accepts the job.
	var header http.Header
	err := retry(ctx, busyTime, func(err *httpError) bool {
		return err.code == http.StatusConflict || err.code == http.StatusServiceUnavailable
	}, func(ctx context.Context) (err error) {
		_, header, err = do(ctx, j.client, http.MethodPost, j.root+"/ScanJobs", j.body, maxDocumentBytes)
		return err
	})
	if err != nil {
		return "", errors.Wrap(err, "start the scan")
	}

	// Take only the path from the answer, so the scanner cannot send the next
	// requests to another host.
	location, err := url.Parse(header.Get("Location"))
	if err != nil || location.Path == "" {
		return "", errors.New("the scanner did not name the scan it started")
	}
	base, err := url.Parse(j.root + "/ScanJobs")
	if err != nil {
		return "", err
	}
	resolved := base.ResolveReference(&url.URL{Path: location.Path})
	return strings.TrimSuffix(resolved.String(), "/"), nil
}

// nextPage returns the job's next page, or nil when there are no more.
func (j *job) nextPage(ctx context.Context, address string) ([]byte, error) {
	// Wait while the scanner still scans.
	var data []byte
	err := retry(ctx, pageTime, func(err *httpError) bool {
		return err.code == http.StatusServiceUnavailable
	}, func(ctx context.Context) (err error) {
		data, _, err = do(ctx, j.client, http.MethodGet, address+"/NextDocument", "", maxPageBytes)
		return err
	})

	// Take a missing page as the end of the job.
	var status *httpError
	if errors.As(err, &status) && (status.code == http.StatusNotFound || status.code == http.StatusGone) {
		return nil, nil
	}
	return data, errors.Wrap(err, "read the page")
}

// describePage measures a page and refuses one whose size shows that the
// scanner ignored the settings.
func (j *job) describePage(data []byte) (*paper_scanner.Page, error) {
	// Read the picture's size from its header.
	config, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, errors.Wrap(err, "the scanner sent a damaged page")
	}

	// Compare it with the requested area at the requested resolution.
	resolution := int(j.settings.GetResolution())
	if !isNear(config.Width*300/resolution, int(j.width)) || !isNear(config.Height*300/resolution, int(j.height)) {
		return nil, errors.Errorf(
			"the scanner ignored the settings: it sent %dx%d pixels at %d dpi", config.Width, config.Height, resolution,
		)
	}
	mode := paper_scanner.ColorMode_COLOR_MODE_COLOR
	if config.ColorModel == color.GrayModel {
		mode = paper_scanner.ColorMode_COLOR_MODE_GRAY
	}
	return &paper_scanner.Page{
		Width:      uint32(config.Width),  //nolint:gosec // decoded as positive.
		Height:     uint32(config.Height), //nolint:gosec // decoded as positive.
		Resolution: j.settings.GetResolution(),
		ColorMode:  mode,
		DataSize:   uint64(len(data)),
	}, nil
}

// isNear reports whether two lengths in 1/300 inch match closely enough.
func isNear(a, b int) bool {
	return max(a, b)-min(a, b) <= sizeTolerance
}

// retry calls fn until it succeeds, fails with an error that again does not
// accept, or limit passes. It returns the last error.
func retry(ctx context.Context, limit time.Duration, again func(*httpError) bool, fn func(context.Context) error) error {
	// Bound all the tries together.
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	ticker := time.NewTicker(retryEvery) //gostyle:timer external
	defer ticker.Stop()

	// Try again on each interval.
	for {
		err := fn(ctx)
		var status *httpError
		if !errors.As(err, &status) || !again(status) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-ticker.C:
		}
	}
}

// do sends one request and returns the body, up to limit bytes, with the
// headers. A failed HTTP status is a *httpError.
func do(ctx context.Context, client *http.Client, method, address, body string, limit int64) ([]byte, http.Header, error) {
	// Send the request, with an XML body if there is one.
	request, err := http.NewRequestWithContext(ctx, method, address, strings.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	if body != "" {
		request.Header.Set("Content-Type", "text/xml")
	}
	reply, err := client.Do(request)
	if err != nil {
		return nil, nil, err
	}
	defer reply.Body.Close()
	if reply.StatusCode < 200 || reply.StatusCode > 299 {
		return nil, nil, &httpError{code: reply.StatusCode}
	}

	// Read the whole body, refusing one that is too long.
	data, err := io.ReadAll(io.LimitReader(reply.Body, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(data)) > limit {
		return nil, nil, errors.New("the scanner sent too much data")
	}
	return data, reply.Header, nil
}

// newState translates a pwg:State.
func newState(state string) paper.State {
	switch state {
	case "Idle":
		return paper.State_STATE_IDLE
	case "Processing", "Testing":
		return paper.State_STATE_BUSY
	case "Stopped", "Down":
		return paper.State_STATE_STOPPED
	default:
		return paper.State_STATE_UNKNOWN
	}
}

// _ is a type assertion.
var _ paper_scanner.Driver = (*Scanner)(nil)
