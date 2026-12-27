package bucket_test

import (
	"bytes"
	"testing"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/db/block"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/util/blockenc"
)

// keyConf returns a transform that encrypts with enc under a key filled with
// seed.
func keyConf(t *testing.T, enc blockenc.BlockEnc, seed byte) *block_transform.Config {
	t.Helper()
	conf, err := block_transform.NewConfig([]config.Config{&transform_blockenc.Config{BlockEnc: enc, Key: bytes.Repeat([]byte{seed}, 32)}})
	if err != nil {
		t.Fatal(err)
	}
	return conf
}

// TestEarlierConfsReadUnmarkedBlocks adds and switches the transforms of a head
// and checks that its transformer writes under the current one, reads a block
// of every listed one whether a ref names the right conf, another or none, and
// refuses a block of an unlisted one or a changed block.
func TestEarlierConfsReadUnmarkedBlocks(t *testing.T) {
	// Encode a block under four keys.
	sfs := block_transform.NewStepFactorySet()
	sfs.AddStepFactory(transform_blockenc.NewStepFactory())
	enc := blockenc.BlockEnc_BlockEnc_AES_256_GCM
	plain := []byte("a block")
	encode := func(conf *block_transform.Config) []byte {
		t.Helper()
		xfrm, err := block_transform.NewTransformer(controller.ConstructOpts{}, sfs, conf)
		if err != nil {
			t.Fatal(err)
		}
		out, err := xfrm.EncodeBlock(bytes.Clone(plain))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	// List key 3 on a head that never switched, then switch to key 2.
	root, err := block.BuildBlockRef(encode(keyConf(t, enc, 1)), nil)
	if err != nil {
		t.Fatal(err)
	}
	start := &bucket.ObjectRef{RootRef: root, TransformConf: keyConf(t, enc, 1)}
	head, err := start.WithEarlierTransformConf(keyConf(t, enc, 3))
	if err != nil {
		t.Fatal(err)
	}
	if again, err := head.WithEarlierTransformConf(keyConf(t, enc, 3)); err != nil || again != head {
		t.Fatalf("listing a listed conf built %v, %v", again, err)
	}
	if start.GetTransformConfId() != 0 || head.GetTransformConfId() != 1 || head.GetEarlierTransformConfs()[0].GetId() != 2 {
		t.Fatalf("listed %v from %v", head, start)
	}
	if head, err = head.SwitchTransformConf(keyConf(t, enc, 2)); err != nil {
		t.Fatal(err)
	}
	if err := head.Validate(); err != nil || head.GetTransformConfId() != 3 || head.GetRootRef().GetTransformId() != 1 {
		t.Fatalf("switched head %v: %v", head, err)
	}

	// Read each block with every transformer of the head.
	xfrm, err := block_transform.NewTransformerForHead(controller.ConstructOpts{}, sfs, head)
	if err != nil {
		t.Fatal(err)
	}
	xfrms, err := block.HeadTransformers(xfrm)
	if err != nil || len(xfrms) != 3 {
		t.Fatalf("%d transformers, %v", len(xfrms), err)
	}
	for i, x := range xfrms {
		for seed := byte(1); seed <= 4; seed++ {
			data := encode(keyConf(t, enc, seed))
			got, err := x.DecodeBlock(bytes.Clone(data))
			if listed := seed != 4; (err == nil) != listed || (listed && !bytes.Equal(got, plain)) {
				t.Fatalf("transformer %d read a block of key %d as %q, %v", i, seed, got, err)
			}
			data[len(data)/2] ^= 1
			if got, err := x.DecodeBlock(data); err == nil {
				t.Fatalf("transformer %d read a changed block as %q", i, got)
			}
		}
	}

	// Write under the current one.
	out, err := xfrm.EncodeBlock(bytes.Clone(plain))
	if err != nil || !bytes.Equal(out, encode(keyConf(t, enc, 2))) {
		t.Fatalf("the head does not write under its current conf: %v", err)
	}
}

// TestNilEarlierTransformConf lists an earlier encoding on an empty head.
func TestNilEarlierTransformConf(t *testing.T) {
	conf := keyConf(t, blockenc.BlockEnc_BlockEnc_AES_256_GCM, 1)
	head, err := (*bucket.ObjectRef)(nil).WithEarlierTransformConf(conf)
	if err != nil || !head.ListsTransformConf(conf) || head.GetTransformConfId() != 1 {
		t.Fatalf("empty head with earlier transform: %v, %v", head, err)
	}
}
