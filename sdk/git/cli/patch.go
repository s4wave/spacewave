//go:build !js

package git_cli

import (
	"bytes"
	"strconv"
	"strings"

	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/format/diff"
	diff_util "github.com/go-git/go-git/v6/utils/diff"
	"github.com/sergi/go-diff/diffmatchpatch"
)

const (
	// binaryPrefix is how much of a file is searched for a zero byte, which
	// marks it as binary.
	binaryPrefix = 8000
	// statWidth is the width of the lines that --stat prints.
	statWidth = 80
	// statBinary is what --stat prints for a binary file.
	statBinary = "Bin"
)

// isBinary reports whether either version of the file is binary.
func (f *fileDiff) isBinary() bool {
	for _, content := range [][]byte{f.before, f.after} {
		if bytes.IndexByte(content[:min(len(content), binaryPrefix)], 0) >= 0 {
			return true
		}
	}
	return false
}

// chunks returns the steps from the old lines to the new ones.
func (f *fileDiff) chunks() []diff.Chunk {
	// A binary file is not compared by line.
	if f.isBinary() {
		return nil
	}
	operations := map[diffmatchpatch.Operation]diff.Operation{
		diffmatchpatch.DiffEqual:  diff.Equal,
		diffmatchpatch.DiffInsert: diff.Add,
		diffmatchpatch.DiffDelete: diff.Delete,
	}
	steps := diff_util.Do(string(f.before), string(f.after))
	chunks := make([]diff.Chunk, 0, len(steps))
	for _, step := range steps {
		chunks = append(chunks, &patchChunk{content: step.Text, operation: operations[step.Type]})
	}
	return chunks
}

// patch returns the patch of the file, which prints its path as name.
func (f *fileDiff) patch(name string) diff.Patch {
	// A file that does not exist has no version.
	out := &patchFile{binary: f.isBinary(), chunks: f.chunks()}
	if hash := f.change.GetOldHash(); hash != "" {
		out.from = &patchVersion{path: name, hash: hash, mode: f.change.GetOldMode()}
	}
	if hash := f.change.GetNewHash(); hash != "" {
		out.to = &patchVersion{path: name, hash: hash, mode: f.change.GetNewMode()}
	}
	return patchFiles{out}
}

// patchFiles is a patch of several files.
type patchFiles []diff.FilePatch

// FilePatches returns the files.
func (p patchFiles) FilePatches() []diff.FilePatch {
	return p
}

// Message returns the empty message of the patch.
func (p patchFiles) Message() string {
	return ""
}

// patchFile is the patch of one file.
type patchFile struct {
	// from is the old version, nil for a new file.
	from *patchVersion
	// to is the new version, nil for a deleted file.
	to *patchVersion
	// binary is whether the file is binary.
	binary bool
	// chunks are the steps between the versions.
	chunks []diff.Chunk
}

// IsBinary reports whether the file is binary.
func (p *patchFile) IsBinary() bool {
	return p.binary
}

// Files returns the versions of the file. A missing one is a nil interface.
func (p *patchFile) Files() (from, to diff.File) {
	if p.from != nil {
		from = p.from
	}
	if p.to != nil {
		to = p.to
	}
	return from, to
}

// Chunks returns the steps between the versions.
func (p *patchFile) Chunks() []diff.Chunk {
	return p.chunks
}

// patchVersion is one version of a file in a patch.
type patchVersion struct {
	// path is the path as printed.
	path string
	// hash is the hash of the blob.
	hash string
	// mode is the Git file mode.
	mode uint32
}

// Hash returns the hash of the blob.
func (v *patchVersion) Hash() plumbing.Hash {
	return plumbing.NewHash(v.hash)
}

// Mode returns the file mode.
func (v *patchVersion) Mode() filemode.FileMode {
	return filemode.FileMode(v.mode)
}

// Path returns the path as printed.
func (v *patchVersion) Path() string {
	return v.path
}

// patchChunk is one step of a patch.
type patchChunk struct {
	// content holds the lines of the step.
	content string
	// operation is what the step does with them.
	operation diff.Operation
}

// Content returns the lines of the step.
func (p *patchChunk) Content() string {
	return p.content
}

// Type returns what the step does with the lines.
func (p *patchChunk) Type() diff.Operation {
	return p.operation
}

// fileStat counts the changed lines of a file.
type fileStat struct {
	// path is the path of the file.
	path string
	// binary is whether the file is binary, which has no lines.
	binary bool
	// added is the number of new lines.
	added int
	// deleted is the number of deleted lines.
	deleted int
}

// stat counts the changed lines.
func (f *fileDiff) stat() fileStat {
	stat := fileStat{path: f.change.GetPath(), binary: f.isBinary()}
	for _, chunk := range f.chunks() {
		lines := strings.Count(chunk.Content(), "\n")
		if chunk.Content() != "" && !strings.HasSuffix(chunk.Content(), "\n") {
			lines++
		}
		switch chunk.Type() {
		case diff.Add:
			stat.added += lines
		case diff.Delete:
			stat.deleted += lines
		}
	}
	return stat
}

// printNumStat prints the counts for a script.
func (c *command) printNumStat(stats []fileStat, end string) {
	for _, stat := range stats {
		name := stat.path
		if end == "\n" {
			name = c.quotePlain(name)
		}
		if stat.binary {
			c.printf("-\t-\t%s%s", name, end)
			continue
		}
		c.printf("%d\t%d\t%s%s", stat.added, stat.deleted, name, end)
	}
}

// printStat prints the counts with a bar for each file.
func (c *command) printStat(stats []fileStat) {
	// Measure the columns.
	var nameWidth, most int
	for _, stat := range stats {
		nameWidth = max(nameWidth, len(c.quotePlain(stat.path)))
		most = max(most, stat.added+stat.deleted)
	}
	countWidth := len(strconv.Itoa(most))
	if hasBinary(stats) {
		countWidth = max(countWidth, len(statBinary))
	}

	// Scale the bars so that the longest fits. A changed line shows as at least
	// one character.
	barWidth := max(10, statWidth-nameWidth-countWidth-len("  |  "))
	scale := func(lines int) int {
		if most <= barWidth || lines == 0 {
			return lines
		}
		return max(1, lines*barWidth/most)
	}
	for _, stat := range stats {
		name := c.quotePlain(stat.path)
		if stat.binary {
			c.printf(" %-*s | %*s\n", nameWidth, name, countWidth, statBinary)
			continue
		}
		bar := strings.Repeat("+", scale(stat.added)) + strings.Repeat("-", scale(stat.deleted))
		line := " " + name + strings.Repeat(" ", nameWidth-len(name)) + " | "
		count := strconv.Itoa(stat.added + stat.deleted)
		line += strings.Repeat(" ", countWidth-len(count)) + count + " " + bar
		c.println(strings.TrimRight(line, " "))
	}
}

// hasBinary reports whether one of the files is binary.
func hasBinary(stats []fileStat) bool {
	for _, stat := range stats {
		if stat.binary {
			return true
		}
	}
	return false
}

// printStatTotal prints the sum of the counts.
func (c *command) printStatTotal(stats []fileStat) {
	// Print nothing without changes.
	if len(stats) == 0 {
		return
	}
	var added, deleted int
	for _, stat := range stats {
		added += stat.added
		deleted += stat.deleted
	}
	c.println(statTotal(len(stats), added, deleted))
}

// statTotal describes the sum of the changes as Git does.
func statTotal(files, added, deleted int) string {
	// Leave out the side without changes, unless both have none.
	line := " " + plural(files, "file") + " changed"
	if added != 0 || deleted == 0 {
		line += ", " + plural(added, "insertion") + "(+)"
	}
	if deleted != 0 || added == 0 {
		line += ", " + plural(deleted, "deletion") + "(-)"
	}
	return line
}

// plural formats a count with its noun.
func plural(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return strconv.Itoa(n) + " " + noun
}

// _ is a type assertion.
var _ diff.Patch = (patchFiles)(nil)

// _ is a type assertion.
var _ diff.FilePatch = (*patchFile)(nil)

// _ is a type assertion.
var _ diff.File = (*patchVersion)(nil)

// _ is a type assertion.
var _ diff.Chunk = (*patchChunk)(nil)
