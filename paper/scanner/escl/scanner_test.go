package paper_scanner_escl

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/s4wave/spacewave/paper"
	paper_scanner "github.com/s4wave/spacewave/paper/scanner"
)

// testCapabilities is the answer of a scanner that has only glass.
const testCapabilities = `<?xml version="1.0"?>
<scan:ScannerCapabilities xmlns:scan="http://schemas.hp.com/imaging/escl/2011/05/03" xmlns:pwg="http://www.pwg.org/schemas/2010/12/sm">
<pwg:Version>2.63</pwg:Version><pwg:MakeAndModel>Test Scanner</pwg:MakeAndModel>
<scan:Platen><scan:PlatenInputCaps><scan:MaxWidth>2550</scan:MaxWidth><scan:MaxHeight>3507</scan:MaxHeight>
<scan:SettingProfiles><scan:SettingProfile><scan:ColorModes><scan:ColorMode>Grayscale8</scan:ColorMode><scan:ColorMode>RGB24</scan:ColorMode></scan:ColorModes>
<scan:SupportedResolutions><scan:DiscreteResolutions>
<scan:DiscreteResolution><scan:XResolution>100</scan:XResolution><scan:YResolution>100</scan:YResolution></scan:DiscreteResolution>
<scan:DiscreteResolution><scan:XResolution>300</scan:XResolution><scan:YResolution>300</scan:YResolution></scan:DiscreteResolution>
</scan:DiscreteResolutions></scan:SupportedResolutions></scan:SettingProfile></scan:SettingProfiles>
</scan:PlatenInputCaps></scan:Platen></scan:ScannerCapabilities>`

// fakeScanner is an eSCL scanner that keeps a job open, and refuses the next
// one, until a caller asks past the last page or deletes the job.
type fakeScanner struct {
	// mtx guards the fields below it.
	mtx sync.Mutex
	// capabilities is the ScannerCapabilities document.
	capabilities string
	// page is the picture of each job.
	page []byte
	// dropJobs is how many jobs end without a page.
	dropJobs int
	// open is set while a job is open.
	open bool
	// served is set once the open job gave its page.
	served bool
	// jobs is the number of jobs accepted.
	jobs int
	// deleted is the number of jobs deleted.
	deleted int
	// settings is the last ScanSettings document.
	settings string
}

// ServeHTTP answers one eSCL request.
func (f *fakeScanner) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	switch {
	case r.URL.Path == "/eSCL/ScannerCapabilities":
		_, _ = io.WriteString(w, f.capabilities)
	case r.URL.Path == "/eSCL/ScannerStatus":
		_, _ = io.WriteString(w, `<s:ScannerStatus xmlns:s="s" xmlns:pwg="p"><pwg:State>Idle</pwg:State></s:ScannerStatus>`)
	case r.Method == http.MethodPost && f.open:
		w.WriteHeader(http.StatusServiceUnavailable)
	case r.Method == http.MethodPost:
		body, _ := io.ReadAll(r.Body)
		f.settings, f.open, f.served = string(body), true, false
		f.jobs++
		w.Header().Set("Location", "http://scanner.invalid/eSCL/ScanJobs/1")
		w.WriteHeader(http.StatusCreated)
	case r.Method == http.MethodDelete:
		f.open = false
		f.deleted++
	case !f.served && f.jobs > f.dropJobs:
		f.served = true
		_, _ = w.Write(f.page)
	default:
		f.open = false
		w.WriteHeader(http.StatusNotFound)
	}
}

// newFake serves a fake scanner whose page has the given size in pixels.
func newFake(t *testing.T, width, height int) (*fakeScanner, *Scanner) {
	t.Helper()
	var page bytes.Buffer
	if err := jpeg.Encode(&page, image.NewGray(image.Rect(0, 0, width, height)), nil); err != nil {
		t.Fatal(err)
	}
	fake := &fakeScanner{capabilities: testCapabilities, page: page.Bytes()}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return fake, &Scanner{client: server.Client(), identity: &paper.Identity{Id: "x"}, roots: []string{server.URL + "/eSCL"}}
}

// scan runs one scan at 100 dpi and returns its pages.
func scan(ctx context.Context, scanner *Scanner) ([]*paper_scanner.Page, error) {
	var pages []*paper_scanner.Page
	err := scanner.Scan(ctx, &paper_scanner.ScanSettings{Resolution: 100}, func(page *paper_scanner.Page, _ []byte) error {
		pages = append(pages, page)
		return nil
	})
	return pages, err
}

// TestScan verifies a scan's settings and page, and that it closes its job so
// the scanner takes the next one.
func TestScan(t *testing.T) {
	// Read what the scanner can do.
	fake, scanner := newFake(t, 850, 1100)
	status := scanner.ReadStatus(t.Context())
	source := status.FindSource(paper_scanner.Source_SOURCE_GLASS)
	if status.GetState() != paper.State_STATE_IDLE || len(status.GetSources()) != 1 || len(source.GetResolutions()) != 2 || len(source.GetColorModes()) != 2 {
		t.Fatalf("status = %v", status)
	}

	// Scan twice. The second scan fails if the first left its job open.
	for range 2 {
		pages, err := scan(t.Context(), scanner)
		if err != nil {
			t.Fatal(err)
		}
		if len(pages) != 1 || pages[0].GetWidth() != 850 || pages[0].GetColorMode() != paper_scanner.ColorMode_COLOR_MODE_GRAY {
			t.Fatalf("pages = %v", pages)
		}
	}
	if strings.Contains(fake.settings, "\n") {
		t.Fatal("settings contain a line break, which some scanners ignore them for")
	}
	for _, want := range []string{"<pwg:Width>2550</pwg:Width>", "<pwg:Height>3300</pwg:Height>", "Grayscale8", "<scan:XResolution>100<"} {
		if !strings.Contains(fake.settings, want) {
			t.Fatalf("settings lack %s: %s", want, fake.settings)
		}
	}
}

// TestScanRetriesEmptyJob verifies that a job without a page runs once more,
// and only once.
func TestScanRetriesEmptyJob(t *testing.T) {
	fake, scanner := newFake(t, 850, 1100)
	fake.dropJobs = 1
	if pages, err := scan(t.Context(), scanner); err != nil || len(pages) != 1 || fake.jobs != 2 {
		t.Fatalf("pages = %v, err = %v, jobs = %d", pages, err, fake.jobs)
	}
	fake.dropJobs = 100
	if _, err := scan(t.Context(), scanner); err != errNoPage || fake.jobs != 4 {
		t.Fatalf("err = %v, jobs = %d, want errNoPage after 4", err, fake.jobs)
	}
}

// TestScanRefusesIgnoredSettings verifies that a page of another size fails the
// scan and deletes the job.
func TestScanRefusesIgnoredSettings(t *testing.T) {
	fake, scanner := newFake(t, 1700, 2200)
	if _, err := scan(t.Context(), scanner); err == nil || !strings.Contains(err.Error(), "ignored the settings") {
		t.Fatalf("err = %v", err)
	}
	if fake.deleted != 1 || fake.open {
		t.Fatalf("deleted = %d, open = %v", fake.deleted, fake.open)
	}
}

// TestScanRefusesZeroResolution verifies that a scanner which lists only the
// resolution 0 fails the scan, since a page is measured by its resolution.
func TestScanRefusesZeroResolution(t *testing.T) {
	// List 0 in place of each resolution.
	fake, scanner := newFake(t, 850, 1100)
	fake.capabilities = strings.NewReplacer(">100<", ">0<", ">300<", ">0<").Replace(testCapabilities)

	// Leave the choice of the resolution to the scanner.
	err := scanner.Scan(t.Context(), &paper_scanner.ScanSettings{}, func(*paper_scanner.Page, []byte) error { return nil })
	if err == nil || fake.jobs != 0 {
		t.Fatalf("error %v after %d jobs, want a refusal before the first job", err, fake.jobs)
	}
}
