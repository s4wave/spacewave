package os_workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
)

// TestCatalogChunkRoundTripPreservesAllFields verifies lossless multi-chunk
// serialization and reconstruction of an oversized (>10 MB) DomainCatalog
// preserving every help text, menu path, source ref, prerequisite, and digest.
func TestCatalogChunkRoundTripPreservesAllFields(t *testing.T) {
	// Synthesize a >10.5 MB catalog with rich help, menu paths, source refs, and prerequisites.
	helpProse := strings.Repeat("Full kernel Kconfig help prose preserved verbatim across chunks. ", 12)
	symbols := make([]*os_kconfig.SymbolEntry, 0, 11000)
	menus := make([]*os_kconfig.MenuNode, 0, 200)
	for i := range 200 {
		menus = append(menus, &os_kconfig.MenuNode{
			Id:         "menu-" + string(rune('a'+(i%26))),
			ParentId:   "root",
			Title:      "Subsystem Menu",
			IsMenu:     true,
			Visible:    true,
			MenuPath:   []string{"Device Drivers", "Networking", "Wireless"},
			SourceFile: "drivers/net/Kconfig",
			SourceLine: uint32(i + 1),
		})
	}
	for i := range 11000 {
		symbols = append(symbols, &os_kconfig.SymbolEntry{
			Name:           "CONFIG_TEST_DRIVER",
			Prompt:         "Test driver prompt",
			Help:           helpProse,
			MenuPath:       []string{"Device Drivers", "Networking", "Wireless"},
			SourceFile:     "drivers/net/wireless/Kconfig",
			SourceLine:     uint32(i + 10),
			EffectiveValue: "m",
			BaselineValue:  "n",
			Visible:        true,
			Changeable:     true,
			DependsExpr:    "NET && INET",
			Prerequisites: []*os_kconfig.Prerequisite{
				{SymbolName: "CONFIG_NET", CurrentValue: "y", RequiredValue: "y", Satisfied: true, Prompt: "Networking support"},
			},
		})
	}
	orig := &os_kconfig.DomainCatalog{
		Domain:        os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
		CatalogDigest: "linux-exact-digest-0123456789abcdef",
		Menus:         menus,
		Symbols:       symbols,
	}
	origRaw, err := orig.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	if len(origRaw) <= MaxUnaryCatalogBytes {
		t.Fatalf("expected >%d byte fixture, got %d", MaxUnaryCatalogBytes, len(origRaw))
	}

	// Emit chunks and reassemble strictly via CatalogChunkAssembler.
	asm := NewCatalogChunkAssembler()
	chunkCount := 0
	err = SendCatalogChunks(orig, DefaultCatalogChunkBytes, func(chunk *GetCatalogChunk) error {
		chunkCount++
		if len(chunk.GetData()) > DefaultCatalogChunkBytes {
			t.Fatalf("chunk %d exceeded chunk size: %d", chunk.GetChunkIndex(), len(chunk.GetData()))
		}
		return asm.Add(chunk)
	})
	if err != nil {
		t.Fatalf("SendCatalogChunks: %v", err)
	}
	if chunkCount < 20 {
		t.Fatalf("expected >=20 chunks for %d bytes, got %d", len(origRaw), chunkCount)
	}
	decoded, reassembledRaw, err := asm.Finish()
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if string(reassembledRaw) != string(origRaw) {
		t.Fatalf("reassembled raw bytes differ from original")
	}
	if !decoded.EqualVT(orig) {
		t.Fatalf("decoded DomainCatalog differs from original")
	}
}

// TestCatalogChunkAssemblerRejectsMalformedStreams verifies strict fail-closed
// rejection of out-of-order, duplicate, truncated, post-EOF, oversized, header-
// mutated, digest-mismatched, and corrupt protobuf streams.
func TestCatalogChunkAssemblerRejectsMalformedStreams(t *testing.T) {
	// Build a valid 3-chunk reference sequence.
	orig := &os_kconfig.DomainCatalog{
		Domain:        os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		CatalogDigest: "br-digest-abc",
		Symbols: []*os_kconfig.SymbolEntry{
			{Name: "BR2_PACKAGE_JQ", Help: strings.Repeat("jq help ", 80), EffectiveValue: "y"},
		},
	}
	var valid []*GetCatalogChunk
	if err := SendCatalogChunks(orig, 256, func(c *GetCatalogChunk) error {
		valid = append(valid, c.CloneVT())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(valid) < 3 {
		t.Fatalf("expected >=3 valid chunks, got %d", len(valid))
	}

	// Exercise each adversarial stream defect.
	runSeq := func(seq []*GetCatalogChunk) error {
		asm := NewCatalogChunkAssembler()
		for _, c := range seq {
			if err := asm.Add(c); err != nil {
				return err
			}
		}
		_, _, err := asm.Finish()
		return err
	}

	cases := []struct {
		name string
		seq  func() []*GetCatalogChunk
	}{
		{
			name: "empty stream",
			seq:  func() []*GetCatalogChunk { return nil },
		},
		{
			name: "out of order index",
			seq: func() []*GetCatalogChunk {
				s := []*GetCatalogChunk{valid[1].CloneVT(), valid[0].CloneVT()}
				return s
			},
		},
		{
			name: "duplicate chunk index",
			seq: func() []*GetCatalogChunk {
				return []*GetCatalogChunk{valid[0].CloneVT(), valid[0].CloneVT()}
			},
		},
		{
			name: "truncated before eof",
			seq: func() []*GetCatalogChunk {
				return []*GetCatalogChunk{valid[0].CloneVT(), valid[1].CloneVT()}
			},
		},
		{
			name: "premature eof on non-final chunk",
			seq: func() []*GetCatalogChunk {
				c := valid[0].CloneVT()
				c.Eof = true
				return []*GetCatalogChunk{c}
			},
		},
		{
			name: "trailing chunk after eof",
			seq: func() []*GetCatalogChunk {
				out := make([]*GetCatalogChunk, 0, len(valid)+1)
				for _, c := range valid {
					out = append(out, c.CloneVT())
				}
				extra := valid[len(valid)-1].CloneVT()
				extra.ChunkIndex = uint32(len(valid))
				out = append(out, extra)
				return out
			},
		},
		{
			name: "oversized chunk payload",
			seq: func() []*GetCatalogChunk {
				c := valid[0].CloneVT()
				c.Data = make([]byte, MaxCatalogChunkBytes+1)
				c.TotalBytes = uint64(len(c.Data))
				c.TotalChunks = 1
				c.Eof = true
				return []*GetCatalogChunk{c}
			},
		},
		{
			name: "oversized total bytes",
			seq: func() []*GetCatalogChunk {
				c := valid[0].CloneVT()
				c.TotalBytes = MaxCatalogTotalBytes + 1
				return []*GetCatalogChunk{c}
			},
		},
		{
			name: "header mutated mid stream",
			seq: func() []*GetCatalogChunk {
				c0 := valid[0].CloneVT()
				c1 := valid[1].CloneVT()
				c1.CatalogDigest = "tampered"
				return []*GetCatalogChunk{c0, c1}
			},
		},
		{
			name: "sha256 mismatch",
			seq: func() []*GetCatalogChunk {
				out := make([]*GetCatalogChunk, len(valid))
				for i, c := range valid {
					out[i] = c.CloneVT()
				}
				out[0].Data[0] ^= 0xff
				return out
			},
		},
		{
			name: "catalog digest mismatch",
			seq: func() []*GetCatalogChunk {
				out := make([]*GetCatalogChunk, len(valid))
				for i, c := range valid {
					out[i] = c.CloneVT()
					out[i].CatalogDigest = "wrong-catalog-digest"
				}
				return out
			},
		},
		{
			name: "corrupt protobuf with valid sha256",
			seq: func() []*GetCatalogChunk {
				bad := []byte{0xff, 0xff, 0xff, 0xff, 0xff}
				sum := sha256.Sum256(bad)
				return []*GetCatalogChunk{{
					ChunkIndex:    0,
					TotalChunks:   1,
					TotalBytes:    uint64(len(bad)),
					PayloadSha256: hex.EncodeToString(sum[:]),
					Data:          bad,
					Eof:           true,
				}}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := runSeq(tc.seq())
			if !errors.Is(err, ErrInvalidCatalogChunk) {
				t.Fatalf("expected ErrInvalidCatalogChunk, got %v", err)
			}
		})
	}
}
