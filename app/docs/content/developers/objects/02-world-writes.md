---
title: World Writes and Reads
section: objects
order: 2
summary: Write World operations that replay alike on every replica, rehearse them before the writer slot, check them in a test, and look objects up through an index object.
---

Only one writer at a time can change a Space's World. Other devices replay
those changes, so each operation has to produce the same result on every
replica. The four rules below explain how to keep replicas in sync and avoid
delaying other writers. Each rule has a helper or a lint check.

## An operation carries its inputs

Suppose `ApplyWorldOp` reads the clock to timestamp a title change. A second
device might replay that operation an hour later and record a different time
for the same edit.

Set the timestamp and any generated IDs when you build the operation. During
replay, read only the operation and the World. The clock, random values and
network responses can all differ between machines.

```go
// NewSetTitleOp builds the operation, taking the time from the caller.
func NewSetTitleOp(objKey, title string, ts time.Time) *SetTitleOp {
	return &SetTitleOp{
		ObjectKey: objKey,
		Title:     title,
		Timestamp: timestamp.New(ts),
	}
}

// ApplyWorldOp reads only the operation and the World.
func (o *SetTitleOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	if err := o.Validate(); err != nil {
		return false, err
	}
	_, _, err = world.AccessWorldObject(ctx, ws, o.GetObjectKey(), true, func(bcs *block.Cursor) error {
		return writeTitle(ctx, bcs, o.GetTitle(), o.GetTimestamp())
	})
	return false, err
}
```

Work outside the World, such as fetching a file, belongs before the operation:
fetch it, write its blocks, and give the operation their refs.

## Rehearse before the writer slot

Other writers have to wait while you hold the writer slot, even if you're just
waiting for a disk read. `world.ApplyRehearsed` first runs your operation on a
temporary fork of the latest World. This rehearsal takes no lock and never
commits. It brings the blocks into memory before the operation runs again with
the writer slot.

```go
_, _, err := world.ApplyRehearsed(ctx, ws, op, sender)
```

If the rehearsal fails because an object is missing, for example, you get the
error without taking the writer slot. A successful rehearsal doesn't guarantee
a successful write. The World may change before you acquire the slot, so the
second run checks the current head and determines the final result.

Use `ApplyRehearsed` only for operations with no side effects outside the
World. Otherwise, running the operation twice could repeat an external action.

## Check an operation in a test

`world_opcheck.Check` validates the operation, rehearses it and applies it
under the writer lock. It then decodes the operation and replays it on a
second replica after a short delay.

The test fails if the runs disagree or produce different Worlds. During the
check, the HTTP transport rejects every request, so a network call from
`ApplyWorldOp` also fails the test.

```go
func TestSetTitleConforms(t *testing.T) {
	ts := time.Unix(1_800_000_000, 0)
	world_opcheck.Check(t, world_opcheck.Case{
		Setup: func(ctx context.Context, ws world.WorldState) error {
			_, _, err := ws.ApplyWorldOp(ctx, NewCreateNoteOp("note/a", ts), "")
			return err
		},
		Op:       NewSetTitleOp("note/a", "Groceries", ts),
		LookupOp: lookupNoteOp,
	})
}
```

Run this check for every operation type you register. If the operation reads
the clock, look for a mismatch between the two World roots. If it makes a
network request, the test fails at the call itself.

## Look objects up through an index object

A query that specifies only a predicate scans every quad with that predicate
in the World. The graph indexes subjects and objects, so you can narrow the
search by supplying either one.

For example, to list notes, link each new note to a shared index object. Query
that index when you need the list.

```go
// Link the note to the notes index when the operation creates it.
err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys("notes", "<note>", noteKey, ""))

// List the notes by the index object.
quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys("notes", "<note>", "", ""), 0)
```

Object types work this way already: `world_types.ListObjectsWithType` reads
the quads that point at the type's object. The repository lint's `quadscan`
check flags a quad that fixes only the predicate outside tests, whether you
build it with `world.NewGraphQuad` directly or through a helper that forwards
its arguments.
