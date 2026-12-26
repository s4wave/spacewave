//go:build linux

package packtable

import (
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
)

// accept takes any packs.
func accept([]*PackState) error { return nil }

// openAdopted opens the table at path and fails unless it adopted a closed one.
func openAdopted(t *testing.T, path string) *Table {
	t.Helper()
	table, err := Open(path, 0, accept)
	if err != nil {
		t.Fatalf("the table was not adopted: %v", err)
	}
	return table
}

// TestFileKeepsTable changes a table at random across several closes, and each
// process that adopts it finds every entry of the one before.
func TestFileKeepsTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "table")
	table, err := Open(path, 1<<12, accept)
	if err == nil {
		t.Fatal("a table was adopted where none was closed")
	}

	// An empty one, which has no segment yet, is handed over too.
	if err := table.Close(nil); err != nil {
		t.Fatal(err)
	}
	table = openAdopted(t, path)

	rng := rand.New(rand.NewPCG(1, 2)) // #nosec G404 -- a repeatable test.
	want := make(map[Key]Location)
	for round := range 6 {
		// Put, replace and delete more entries than a chunk of the file holds.
		for range 120_000 {
			var k Key
			n := rng.Uint32N(400_000)
			k[0], k[5], k[9], k[15] = byte(n), byte(n>>8), byte(n>>16), byte(n>>3)
			if rng.IntN(3) == 0 {
				delete(want, k)
				table.Delete(k)
				continue
			}
			loc := Location{Pack: rng.Uint32N(1 << 20), Offset: rng.Uint32N(MaxPackBytes), Size: rng.Uint32N(MaxPackBytes), Read: rng.IntN(2) == 0}
			want[k] = loc
			table.Put(k, loc)
		}

		// Hand it over.
		packs := []*PackState{{Number: uint32(round), Seq: 7, Id: "pack", BloomFilter: []byte{1, 2}}} //nolint:gosec // small.
		if err := table.Close(packs); err != nil {
			t.Fatal(err)
		}
		var got []*PackState
		table, err = Open(path, 0, func(packs []*PackState) error { got = packs; return nil })
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || !got[0].EqualVT(packs[0]) {
			t.Fatalf("the packs came back as %v", got)
		}
		if table.Len() != len(want) {
			t.Fatalf("round %d kept %d entries, want %d", round, table.Len(), len(want))
		}
		for k, loc := range want {
			if found, ok := table.Get(k); !ok || found != loc {
				t.Fatalf("round %d locates %x at %v %v, want %v", round, k, found, ok, loc)
			}
		}
	}
	if err := table.Discard(); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(path + "*"); len(left) != 0 {
		t.Fatalf("a discarded table left %v", left)
	}
}

// TestFileRefused changes a closed file in each way the next Open must notice.
// It then gets an empty table that works and can itself be kept.
func TestFileRefused(t *testing.T) {
	state := func(edit func(*TableState)) func(t *testing.T, path string) {
		return func(t *testing.T, path string) {
			// Close the file again with an edited state.
			f, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			h := &file{path: path, f: f}
			s, err := h.readState()
			if err != nil {
				t.Fatal(err)
			}
			edit(s)
			data, err := s.MarshalVT()
			if err != nil {
				t.Fatal(err)
			}
			if err := h.appendState(data); err != nil {
				t.Fatal(err)
			}
			h.release()
		}
	}
	size := func(change int64) func(t *testing.T, path string) {
		return func(t *testing.T, path string) {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(path, max(0, info.Size()+change)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, change := range map[string]func(t *testing.T, path string){
		"cut short":     size(-1),
		"longer":        size(8),
		"empty":         size(-1 << 40),
		"other boot":    state(func(s *TableState) { s.BootId = "another" }),
		"other layout":  state(func(s *TableState) { s.Layout++ }),
		"shared place":  state(func(s *TableState) { s.Partitions[0].Segments[1].Index = s.Partitions[0].Segments[0].Index }),
		"past the file": state(func(s *TableState) { s.Partitions[0].Segments[0].Index = 1 << 30 }),
		"gap":           state(func(s *TableState) { s.Partitions[0].Segments = s.Partitions[0].Segments[1:] }),
		"three parts":   state(func(s *TableState) { s.Partitions = append(s.Partitions, s.Partitions[0], s.Partitions[0]) }),
		"damaged state": func(t *testing.T, path string) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			data[len(data)-footerBytes-3] ^= 4
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"readable by others": func(t *testing.T, path string) {
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"a link": func(t *testing.T, path string) {
			if err := os.Rename(path, path+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(path+".real", path); err != nil {
				t.Fatal(err)
			}
		},
		"never closed": func(t *testing.T, path string) {
			// Leave the file as a process that was killed does.
			table := openAdopted(t, path)
			table.Put(Key{9, 9}, Location{Size: 1})
			table.file.release()
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Close a table of several segments and change its file.
			path := filepath.Join(t.TempDir(), "table")
			table, _ := Open(path, 0, accept)
			for i := range 5000 {
				table.Put(Key{byte(i), byte(i >> 8)}, Location{Size: 1})
			}
			if err := table.Close(nil); err != nil {
				t.Fatal(err)
			}
			change(t, path)

			// Get an empty table, and keep it.
			table, err := Open(path, 0, accept)
			if err == nil || table.Len() != 0 {
				t.Fatalf("the table was adopted with %d entries", table.Len())
			}
			table.Put(Key{1}, Location{Size: 2})
			if err := table.Close(nil); err != nil {
				t.Fatal(err)
			}
			if table = openAdopted(t, path); table.Len() != 1 {
				t.Fatalf("the new table kept %d entries, want 1", table.Len())
			}
			if err := table.Discard(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestFileOutOfMemory lets the file system refuse to grow the file. The table
// goes on, on the heap, and Close leaves no file.
func TestFileOutOfMemory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "table")
	table, _ := Open(path, 0, accept)
	put := func(from, to int) {
		for i := from; i < to; i++ {
			table.Put(Key{byte(i), byte(i >> 8), byte(i >> 16)}, Location{Size: 1})
		}
	}
	put(0, 5000)

	// Fail the next growth, as a full file system does.
	refused := errors.New("no space")
	table.file.err, table.file.size = refused, table.file.used
	put(5000, 50_000)
	for i := range 50_000 {
		if _, ok := table.Get(Key{byte(i), byte(i >> 8), byte(i >> 16)}); !ok {
			t.Fatalf("entry %d is missing", i)
		}
	}
	if err := table.Close(nil); !errors.Is(err, refused) {
		t.Fatalf("close = %v, want %v", err, refused)
	}
	if left, _ := filepath.Glob(path + "*"); len(left) != 0 {
		t.Fatalf("the close left %v", left)
	}
}
