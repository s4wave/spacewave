package volume_scoped

import (
	"context"
	"fmt"
	"regexp"
	"testing"

	"github.com/s4wave/spacewave/db/bucket"
	bucket_store "github.com/s4wave/spacewave/db/bucket/store"
)

type stubBucketStore struct {
	bucket_store.Store
	infos []*bucket.BucketInfo
}

func (s *stubBucketStore) ListBucketInfo(_ context.Context, idRegex *regexp.Regexp) ([]*bucket.BucketInfo, error) {
	out := make([]*bucket.BucketInfo, 0, len(s.infos))
	for _, info := range s.infos {
		if idRegex == nil || idRegex.MatchString(info.GetConfig().GetId()) {
			out = append(out, info)
		}
	}
	return out, nil
}

func BenchmarkScopedListBucketInfo(b *testing.B) {
	const prefix = "space-a/plugin-a/"
	infos := make([]*bucket.BucketInfo, 32)
	for i := range infos {
		infos[i] = &bucket.BucketInfo{
			Config: &bucket.Config{
				Id: fmt.Sprintf("%sbucket-%02d", prefix, i),
			},
		}
	}
	bs := &bucketStore{inner: &stubBucketStore{infos: infos}, prefix: prefix}
	filter := regexp.MustCompile("^bucket-0[0-3]$")
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		got, err := bs.ListBucketInfo(ctx, filter)
		if err != nil || len(got) != 4 {
			b.Fatalf("ListBucketInfo: len=%d err=%v", len(got), err)
		}
	}
}
