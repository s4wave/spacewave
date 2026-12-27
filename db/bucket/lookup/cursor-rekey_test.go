package bucket_lookup

import (
	"bytes"
	"testing"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	transform_gzip "github.com/s4wave/spacewave/db/block/transform/gzip"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/sirupsen/logrus"
)

// rekeyConf returns a transform whose key is key repeated and comes from epoch
// of scope, or from none for epoch zero.
func rekeyConf(t *testing.T, key byte, scope string, epoch uint64) *block_transform.Config {
	t.Helper()
	enc := &transform_blockenc.Config{
		BlockEnc: blockenc.BlockEnc_BlockEnc_XCHACHA20_POLY1305,
		Key:      bytes.Repeat([]byte{key}, 32),
	}
	if epoch != 0 {
		enc.KeyOrigin = &transform_blockenc.KeyOrigin{Scope: scope, Epoch: epoch}
	}
	conf, err := block_transform.NewConfig([]config.Config{enc})
	if err != nil {
		t.Fatal(err)
	}
	return conf
}

// TestFollowRefLeavesReplacedKey follows refs that name each kind of transform
// from a head that moved to the key of a newer epoch. Only a ref under a key the
// head replaced writes under the head's, and it still reads its own blocks.
func TestFollowRefLeavesReplacedKey(t *testing.T) {
	// Build a head that moved from its first key to epoch 1's, then to 2's.
	ctx := t.Context()
	first, second, third := rekeyConf(t, 1, "", 0), rekeyConf(t, 2, "space", 1), rekeyConf(t, 3, "space", 2)
	newer, foreign := rekeyConf(t, 4, "space", 3), rekeyConf(t, 5, "other", 1)
	head := &bucket.ObjectRef{BucketId: "b", TransformConf: first}
	var err error
	for _, conf := range []*block_transform.Config{second, third} {
		if head, err = head.SwitchTransformConf(conf); err != nil {
			t.Fatal(err)
		}
	}
	for _, conf := range []*block_transform.Config{newer, foreign} {
		if head, err = head.WithEarlierTransformConf(conf); err != nil {
			t.Fatal(err)
		}
	}

	// Open a cursor at it.
	open := func(head *bucket.ObjectRef) *Cursor {
		xfrm, err := block_transform.NewTransformerForHead(controller.ConstructOpts{}, transform_all.BuildFactorySet(), head)
		if err != nil {
			t.Fatal(err)
		}
		return NewCursor(ctx, nil, logrus.NewEntry(logrus.New()), transform_all.BuildFactorySet(), block_mock.NewMockStore(0), xfrm, head, &bucket.BucketOpArgs{BucketId: "b"}, head.GetTransformConf())
	}
	cursor := open(head)
	unlisted := rekeyConf(t, 6, "", 0)

	// The head compressed with gzip under its first key, and listed no conf when
	// it left gzip.
	compressed, err := block_transform.NewConfig([]config.Config{&transform_gzip.Config{}})
	if err != nil {
		t.Fatal(err)
	}
	compressed.Steps = append(compressed.Steps, first.CloneVT().GetSteps()...)
	for _, tc := range []struct {
		name        string
		ref, writes *block_transform.Config
	}{
		{"the first key", first, third},
		{"the first key with another compression", compressed, third},
		{"an earlier epoch's key", second, third},
		{"the head's key", third, third},
		{"a newer epoch's key", newer, newer},
		{"another scope's key", foreign, foreign},
		{"a key the head does not list", unlisted, unlisted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Write a block under the ref's own conf.
			data := []byte("written under the ref's own key")
			own := open(&bucket.ObjectRef{BucketId: "b", TransformConf: tc.ref})
			own.bkt = cursor.bkt
			root, _, err := own.PutBlock(ctx, data, nil)
			if err != nil {
				t.Fatal(err)
			}

			// Follow the ref, read the block, and check the key it writes under.
			ref := &bucket.ObjectRef{BucketId: "b", TransformConf: tc.ref, RootRef: root}
			was := ref.Clone()
			followed, err := cursor.FollowRef(ctx, ref)
			if err != nil {
				t.Fatal(err)
			}
			defer followed.Release()
			if got, found, err := followed.GetBlock(ctx, root); err != nil || !found || !bytes.Equal(got, data) {
				t.Fatalf("read %q, found %v: %v", got, found, err)
			}
			if !followed.GetRef().GetTransformConf().EqualVT(tc.writes) {
				t.Fatal("the followed ref names the wrong key")
			}
			put, _, err := followed.PutBlock(ctx, []byte("later"), nil)
			if err != nil {
				t.Fatal(err)
			}
			reader := open(&bucket.ObjectRef{BucketId: "b", TransformConf: tc.writes})
			reader.bkt = cursor.bkt
			if got, _, err := reader.GetBlock(ctx, put); err != nil || string(got) != "later" {
				t.Fatalf("the followed cursor wrote under another key: %v", err)
			}
			if !ref.EqualsRef(was) {
				t.Fatal("following changed the caller's ref")
			}
		})
	}
}
