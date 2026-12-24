package repofs

import (
	git_unixfs "github.com/s4wave/spacewave/db/git/unixfs"
)

// changeSources reports a change to any of several sources.
type changeSources []git_unixfs.DotGitFSCursorChangeSource

// AddDotGitChangeCb registers cb with every source.
func (s changeSources) AddDotGitChangeCb(cb func()) func() {
	rels := make([]func(), len(s))
	for i, src := range s {
		rels[i] = src.AddDotGitChangeCb(cb)
	}
	return func() {
		for _, rel := range rels {
			rel()
		}
	}
}

// _ is a type assertion
var _ git_unixfs.DotGitFSCursorChangeSource = (changeSources)(nil)
