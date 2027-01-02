package s4wave_world

import (
	"context"
	"fmt"
	"testing"

	"github.com/s4wave/spacewave/db/world"
)

// pageService answers each page request with the bodies of its first keys.
type pageService struct {
	SRPCWorldStateResourceServiceClient
	// bodies is the number of bodies one page holds.
	bodies int
	// keyBytes counts the bytes of the keys every request carried.
	keyBytes int
}

// GetObjectBodiesBatch answers with one page.
func (s *pageService) GetObjectBodiesBatch(
	_ context.Context,
	req *GetObjectBodiesBatchRequest,
) (SRPCWorldStateResourceService_GetObjectBodiesBatchClient, error) {
	// Count the keys the request carries.
	keys := req.GetObjectKeys()
	for _, key := range keys {
		s.keyBytes += len(key)
	}

	// Answer the first of them.
	page := make([]*ObjectBody, min(s.bodies, len(keys)))
	for i := range page {
		page[i] = &ObjectBody{ObjectKey: keys[i]}
	}
	return &objectBodiesBatchClient{pages: []*GetObjectBodiesBatchResponse{{Bodies: page}}}, nil
}

// readPages reads every key in pages and returns the number of bodies read.
func readPages(tb testing.TB, service *pageService, keys []string) int {
	tb.Helper()
	for start := 0; start < len(keys); {
		page, consumed, _, err := GetObjectBodiesPage(tb.Context(), service, keys[start:], world.ObjectBodiesBatchByteBudget)
		if err != nil {
			tb.Fatal(err)
		}
		if page[0].ObjectKey != keys[start] {
			tb.Fatalf("page at %d starts at %q", start, page[0].ObjectKey)
		}
		if consumed == 0 {
			return start + len(page)
		}
		start += int(consumed)
	}
	return len(keys)
}

// pageKeys returns n object keys of an ordinary length.
func pageKeys(n int) []string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("document/01m53bk6w4stp0d9mb%08d", i)
	}
	return keys
}

// TestGetObjectBodiesPageBoundsKeys reads many large bodies in pages and checks
// that the requests do not carry every unread key again for each page.
func TestGetObjectBodiesPageBoundsKeys(t *testing.T) {
	// Read each key once, 80 bodies of 100 KiB to a page of 8 MiB.
	const n = 200_000
	keys, service := pageKeys(n), &pageService{bodies: 80}
	if got := readPages(t, service, keys); got != n {
		t.Fatalf("read %d bodies, want %d", got, n)
	}

	// The keys of one request cost at most a sixteenth of the page it reads.
	pages := n / service.bodies
	if limit := pages * world.ObjectBodiesBatchByteBudget / 16; service.keyBytes > limit {
		t.Fatalf("%d pages sent %d key bytes, want at most %d", pages, service.keyBytes, limit)
	}
}

// BenchmarkGetObjectBodiesPages reads n large bodies in pages of 80.
func BenchmarkGetObjectBodiesPages(b *testing.B) {
	for _, n := range []int{50_000, 500_000} {
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			keys, service := pageKeys(n), &pageService{bodies: 80}
			for b.Loop() {
				readPages(b, service, keys)
			}
			b.ReportMetric(float64(service.keyBytes)/float64(b.N)/(1<<20), "key-MiB/op")
		})
	}
}
