package resource_world

import (
	"strconv"
	"strings"
	"testing"

	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

func BenchmarkObjectMetadataToProto(b *testing.B) {
	in := make([]*world_types.ObjectMetadata, 200)
	for i := range in {
		k := "obj/" + strconv.Itoa(i)
		in[i] = &world_types.ObjectMetadata{
			ObjectKey:       k,
			TypeID:          "note",
			ParentObjectKey: "folder/root",
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		out := objectMetadataToProto(in)
		if len(out) != len(in) {
			b.Fatal("unexpected len")
		}
	}
}

func BenchmarkObjectBodyReuseRecordPage(b *testing.B) {
	tracker := NewObjectBodyReuseTracker(1024)
	bodies := make([]*s4wave_world.ObjectBody, 16)
	for i := range bodies {
		bodies[i] = &s4wave_world.ObjectBody{
			ObjectKey: "obj/" + strconv.Itoa(i),
			Exists:    true,
			Rev:       1,
			ModSeqno:  42,
			Body:      []byte("sample-object-body-payload-0123456789"),
		}
	}
	resp := &s4wave_world.GetObjectBodiesBatchResponse{
		WorldSeqno: 42,
		Bodies:     bodies,
	}
	b.ReportAllocs()
	for b.Loop() {
		tracker.RecordPage(1, 0x1234, "space-1", resp)
	}
}

func BenchmarkSearchMatchKeys(b *testing.B) {
	keys := make([]string, 500)
	titles := make([]string, 500)
	for i := range keys {
		keys[i] = "Space/Projects/Item-" + strconv.Itoa(i)
		titles[i] = "Quarterly Roadmap Document #" + strconv.Itoa(i)
	}
	query := strings.ToLower("Roadmap")
	queryASCII := isASCII(query)
	b.ReportAllocs()
	for b.Loop() {
		matched := 0
		for i, k := range keys {
			if containsLowerFold(k, query, queryASCII) || containsLowerFold(titles[i], query, queryASCII) {
				matched++
			}
		}
		if matched != len(keys) {
			b.Fatal("unexpected match count")
		}
	}
}

func TestContainsLowerFold(t *testing.T) {
	cases := []struct {
		s, q string
		want bool
	}{
		{"Space/Projects/Item-1", "projects", true},
		{"Space/Projects/Item-1", "", true},
		{"Space/Projects/Item-1", "missing", false},
		{"short", "longer-query", false},
		{"Café Résumé", "résumé", true},
		{"Café Résumé", "café", true},
		{"Café Résumé", "other", false},
		{"Ⱥbc", "Ⱥbc", true},
	}
	for _, tc := range cases {
		q := strings.ToLower(tc.q)
		if got := containsLowerFold(tc.s, q, isASCII(q)); got != tc.want {
			t.Errorf("containsLowerFold(%q, %q) = %v, want %v", tc.s, tc.q, got, tc.want)
		}
	}
}
