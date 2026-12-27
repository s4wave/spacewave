package resource_git

import (
	"container/heap"
	"io"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
)

// commitWalk reads a commit and its ancestors, newest first by committer time,
// each once. It ends where a shallow clone's history does, which go-git's own
// iterators cannot: they leave out a parent for every child or for none.
type commitWalk struct {
	repo *git.Repository
	// cuts are the edges where a shallow clone's history ends.
	cuts map[commitEdge]struct{}
	// seen are the commits that are or were in queue.
	seen map[plumbing.Hash]struct{}
	// queue are the commits found and not yet returned.
	queue commitQueue
	// found counts the commits put in queue.
	found int
}

// newCommitWalk starts a walk at start that ends at cuts.
func newCommitWalk(repo *git.Repository, start *object.Commit, cuts map[commitEdge]struct{}) *commitWalk {
	w := &commitWalk{repo: repo, cuts: cuts, seen: make(map[plumbing.Hash]struct{})}
	w.push(start)
	return w
}

// push queues a commit that the walk has not seen.
func (w *commitWalk) push(commit *object.Commit) {
	w.seen[commit.Hash] = struct{}{}
	heap.Push(&w.queue, queuedCommit{commit: commit, order: w.found})
	w.found++
}

// next returns the next commit, or io.EOF after the last one. It fails when a
// parent is missing anywhere but at a cut.
func (w *commitWalk) next() (*object.Commit, error) {
	// Take the newest commit found so far.
	if len(w.queue) == 0 {
		return nil, io.EOF
	}
	commit := heap.Pop(&w.queue).(queuedCommit).commit

	// Queue the parents that this commit leads to first.
	for _, hash := range commit.ParentHashes {
		if _, cut := w.cuts[commitEdge{child: commit.Hash, parent: hash}]; cut {
			continue
		}
		if _, ok := w.seen[hash]; ok {
			continue
		}
		parent, err := w.repo.CommitObject(hash)
		if err != nil {
			return nil, err
		}
		w.push(parent)
	}
	return commit, nil
}

// queuedCommit is a commit that a walk found, and how many it found before.
type queuedCommit struct {
	commit *object.Commit
	order  int
}

// commitQueue is a heap with the newest commit on top. Of two commits from the
// same second, the one found first comes first.
type commitQueue []queuedCommit

// Len returns the number of queued commits.
func (q commitQueue) Len() int { return len(q) }

// Less reports whether the walk returns commit i before commit j.
func (q commitQueue) Less(i, j int) bool {
	a, b := q[i].commit.Committer.When, q[j].commit.Committer.When
	if a.Equal(b) {
		return q[i].order < q[j].order
	}
	return a.After(b)
}

// Swap exchanges two queued commits.
func (q commitQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }

// Push appends a queuedCommit for heap.Push.
func (q *commitQueue) Push(x any) { *q = append(*q, x.(queuedCommit)) }

// Pop removes the last commit for heap.Pop.
func (q *commitQueue) Pop() any {
	// Clear the slot, so the array does not keep the commit.
	last := len(*q) - 1
	item := (*q)[last]
	(*q)[last] = queuedCommit{}
	*q = (*q)[:last]
	return item
}

// _ is a type assertion.
var _ heap.Interface = (*commitQueue)(nil)
