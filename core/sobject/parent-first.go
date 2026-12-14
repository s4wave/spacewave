package sobject

// admitNode is one operation a parentFirst queue offers.
type admitNode struct {
	// op is the operation.
	op *SOOperation
	// inner is the parsed body of op.
	inner *SOOperationInner
	// hash is the hash of op.
	hash string
}

// newAdmitNode parses op's body and hash for a parentFirst queue.
func newAdmitNode(op *SOOperation) (admitNode, error) {
	inner, err := op.UnmarshalInner()
	if err != nil {
		return admitNode{}, err
	}
	return admitNode{op: op, inner: inner, hash: string(op.Hash())}, nil
}

// parentFirst offers operations parent first across authors
// (PendingByteCap.tla Merges). An operation is offered once each of its links,
// its author's previous operation and its parents, is either an operation
// outside the queue that held reports or a queued operation the caller took.
// An operation linking to a queued operation the caller did not take, or to an
// operation outside the queue held does not report, is never offered, and
// neither are its descendants. Among the offered operations the lowest hash
// goes first, as in placeOrder, so the order is deterministic. Of operations
// repeating one hash, only the first is offered. Building the queue reads each
// link once; offering n operations costs O(n log n) on a heap.
type parentFirst struct {
	// nodes are the queued operations.
	nodes []admitNode
	// children holds, per node, the nodes that link to it.
	children [][]int
	// pending holds, per node, its links to nodes not yet taken.
	pending []int
	// blocked marks the nodes never offered: a repeated hash, or a link to an
	// operation outside the queue that is not held.
	blocked []bool
	// ready is a min-heap by hash of the nodes to offer.
	ready []int
}

// newParentFirst queues nodes. held reports whether a link outside nodes names
// an operation the receiver holds or its checkpoint covers. held must not
// suspend: it runs inside the queue's own loop.
func newParentFirst(nodes []admitNode, held func(link *SOOperationPosition) bool) *parentFirst {
	// Index the nodes by hash, blocking a repeat of an earlier node's hash.
	q := &parentFirst{
		nodes:    nodes,
		children: make([][]int, len(nodes)),
		pending:  make([]int, len(nodes)),
		blocked:  make([]bool, len(nodes)),
	}
	index := make(map[string]int, len(nodes))
	for i := range nodes {
		if _, ok := index[nodes[i].hash]; ok {
			q.blocked[i] = true
			continue
		}
		index[nodes[i].hash] = i
	}

	// Count each node's links to other nodes and index its children. A link
	// to neither a node nor a held operation blocks the node for good.
	for i := range nodes {
		if q.blocked[i] {
			continue
		}
		for _, link := range links(nodes[i].inner) {
			if j, ok := index[string(link.GetOpHash())]; ok {
				q.children[j] = append(q.children[j], i)
				q.pending[i]++
				continue
			}
			if !held(link) {
				q.blocked[i] = true
			}
		}
	}

	// Offer first the nodes whose links are all held.
	for i := range nodes {
		if !q.blocked[i] && q.pending[i] == 0 {
			q.push(i)
		}
	}
	return q
}

// next returns the index of the next node to offer, or false when none is
// left. A node the caller does not take stays untaken, so its descendants
// are never offered.
func (q *parentFirst) next() (int, bool) {
	// Pop the lowest hash off the heap.
	if len(q.ready) == 0 {
		return 0, false
	}
	top := q.ready[0]
	last := len(q.ready) - 1
	q.ready[0] = q.ready[last]
	q.ready = q.ready[:last]

	// Sift the moved node down to restore the heap.
	for i := 0; ; {
		least := i
		for _, c := range []int{2*i + 1, 2*i + 2} {
			if c < len(q.ready) && q.less(c, least) {
				least = c
			}
		}
		if least == i {
			break
		}
		q.ready[i], q.ready[least] = q.ready[least], q.ready[i]
		i = least
	}
	return top, true
}

// take records that the caller took node i, offering each child whose links
// are now all taken or held.
func (q *parentFirst) take(i int) {
	for _, child := range q.children[i] {
		q.pending[child]--
		if q.pending[child] == 0 && !q.blocked[child] {
			q.push(child)
		}
	}
}

// push adds node i to the heap of nodes to offer.
func (q *parentFirst) push(i int) {
	// Append i and sift it up past every greater hash.
	q.ready = append(q.ready, i)
	for c := len(q.ready) - 1; c > 0; {
		parent := (c - 1) / 2
		if !q.less(c, parent) {
			break
		}
		q.ready[c], q.ready[parent] = q.ready[parent], q.ready[c]
		c = parent
	}
}

// less orders heap slots a and b by the hash of their nodes.
func (q *parentFirst) less(a, b int) bool {
	return q.nodes[q.ready[a]].hash < q.nodes[q.ready[b]].hash
}
