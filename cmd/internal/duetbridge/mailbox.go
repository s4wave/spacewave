package duetbridge

import (
	"crypto/rand"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"

	"github.com/aperturerobotics/fastjson"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/cmd/internal/duetmail"
	"github.com/s4wave/spacewave/cmd/internal/matrixroom"
)

const (
	// maxUnreadMessages and maxUnreadBytes pause the reading of the room. Later
	// messages stay on the homeserver until there is space. One sync, with the
	// gap it fills, may go over them.
	maxUnreadMessages = 2000
	maxUnreadBytes    = 8 << 20
	// maxRecentEvents bounds the event IDs kept to recognize a repeat.
	maxRecentEvents = 1000
	// maxBatchMessages and maxBatchBytes bound one answer. A batch always holds
	// at least one message.
	maxBatchMessages = 50
	maxBatchBytes    = 1 << 20
)

// errBadCursor reports a position this mailbox never gave out.
var errBadCursor = errors.New("the cursor is not one this bridge gave out")

// unreadMessage is a message the client has not acknowledged.
type unreadMessage struct {
	duetmail.Message
	// seq is the position of the message in the mailbox.
	seq uint64
}

// mailboxState is what the mailbox saves.
type mailboxState struct {
	// room and homeserver name the source of the messages.
	room, homeserver string
	// epoch tells the cursors of this mailbox from those of an earlier one.
	epoch string
	// since is the Matrix position up to which the room has been read.
	since string
	// lastSeq is the position of the newest message.
	lastSeq uint64
	// ackedSeq is the position up to which the client has handled messages.
	ackedSeq uint64
	// unread holds the messages after ackedSeq, oldest first.
	unread []unreadMessage
	// recent holds the newest event IDs, acknowledged ones included.
	recent []string
}

// mailbox keeps the room's messages until the client acknowledges them.
type mailbox struct {
	// path is the state file.
	path string
	// bcast guards state and wakes requests that wait for a message.
	bcast broadcast.Broadcast
	// state is replaced as a whole after it is saved.
	state mailboxState
}

// openMailbox loads the mailbox saved at path, or starts one for room.
func openMailbox(path, homeserver, room string) (*mailbox, error) {
	// Start an empty mailbox when none is saved.
	v, err := readState(path)
	if err != nil {
		return nil, err
	}
	if v == nil {
		var raw [4]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, err
		}
		return &mailbox{path: path, state: mailboxState{
			room: room, homeserver: homeserver, epoch: hex.EncodeToString(raw[:]),
		}}, nil
	}

	// Refuse the mailbox of another room, whose Matrix position means nothing
	// here.
	state := mailboxState{
		room:       duetmail.String(v, "room"),
		homeserver: duetmail.String(v, "homeserver"),
		epoch:      duetmail.String(v, "epoch"),
		since:      duetmail.String(v, "since"),
		lastSeq:    v.GetUint64("last_seq"),
		ackedSeq:   v.GetUint64("acked_seq"),
	}
	if state.room != room || state.homeserver != homeserver {
		return nil, errors.Errorf("%s belongs to another room or homeserver, so use another state directory", path)
	}

	// Load the unread messages and the event IDs seen before.
	for _, item := range v.GetArray("unread") {
		m, err := duetmail.DecodeMessage(item)
		if err != nil {
			return nil, errors.Wrapf(err, "read %s", path)
		}
		state.unread = append(state.unread, unreadMessage{Message: m, seq: item.GetUint64("seq")})
	}
	for _, item := range v.GetArray("recent") {
		state.recent = append(state.recent, string(item.GetStringBytes()))
	}
	return &mailbox{path: path, state: state}, nil
}

// position returns the Matrix position to read from, whether the mailbox has
// space, and a channel that closes when the mailbox changes.
func (m *mailbox) position() (since string, space bool, changed <-chan struct{}) {
	// Measure the unread messages.
	locked := m.bcast.Lock()
	defer locked.Unlock()
	size := 0
	for i := range m.state.unread {
		size += len(m.state.unread[i].Body)
	}
	space = len(m.state.unread) < maxUnreadMessages && size < maxUnreadBytes
	return m.state.since, space, locked.WaitCh()
}

// receive adds events, read from the room up to next. It saves the messages
// and the position together, so a crash neither loses nor repeats one.
func (m *mailbox) receive(events []matrixroom.Event, next string) error {
	// Skip a sync that changes nothing.
	locked := m.bcast.Lock()
	defer locked.Unlock()
	state := m.state
	if len(events) == 0 && next == state.since {
		return nil
	}

	// Number the messages that were not received before.
	state.since = next
	state.unread = slices.Clone(state.unread)
	state.recent = slices.Clone(state.recent)
	known := make(map[string]struct{}, len(state.recent))
	for _, id := range state.recent {
		known[id] = struct{}{}
	}
	for _, ev := range events {
		if _, ok := known[ev.ID]; ok {
			continue
		}
		known[ev.ID] = struct{}{}
		state.lastSeq++
		state.recent = append(state.recent, ev.ID)
		state.unread = append(state.unread, unreadMessage{seq: state.lastSeq, Message: duetmail.Message{
			Cursor:  state.cursor(state.lastSeq),
			EventID: ev.ID,
			Sender:  ev.Sender,
			MsgType: ev.MsgType,
			Body:    ev.Body,
			Time:    ev.Time,
		}})
	}

	// Forget the oldest event IDs, then save and wake the waiting requests.
	if extra := len(state.recent) - maxRecentEvents; extra > 0 {
		state.recent = slices.Delete(state.recent, 0, extra)
	}
	return m.replaceLocked(&locked, state)
}

// read returns the messages after cursor, or after the acknowledged position
// when cursor is empty, and a channel that closes when the mailbox changes.
func (m *mailbox) read(cursor string) (*duetmail.Batch, <-chan struct{}, error) {
	// Resolve the position. A cursor of an earlier mailbox starts this one
	// from the acknowledged position, which repeats messages but skips none.
	locked := m.bcast.Lock()
	defer locked.Unlock()
	after := m.state.ackedSeq
	if cursor != "" {
		epoch, seq, err := parseCursor(cursor)
		if err != nil || (epoch == m.state.epoch && seq > m.state.lastSeq) {
			return nil, nil, errBadCursor
		}
		if epoch == m.state.epoch {
			after = seq
		}
	}

	// Collect one batch, stopping before the message that would exceed it.
	batch := &duetmail.Batch{Cursor: m.state.cursor(after)}
	size := 0
	for i := range m.state.unread {
		// Stop before the message that would exceed the batch.
		msg := &m.state.unread[i]
		if msg.seq <= after {
			continue
		}
		size += len(msg.Body)
		if n := len(batch.Messages); n == maxBatchMessages || (n != 0 && size > maxBatchBytes) {
			break
		}
		batch.Messages = append(batch.Messages, msg.Message)
		batch.Cursor = msg.Cursor
	}
	return batch, locked.WaitCh(), nil
}

// ack saves that the client has handled every message up to cursor. An earlier
// position than the saved one changes nothing.
func (m *mailbox) ack(cursor string) (string, error) {
	// Accept only a position this mailbox gave out.
	locked := m.bcast.Lock()
	defer locked.Unlock()
	state := m.state
	epoch, seq, err := parseCursor(cursor)
	if err != nil || epoch != state.epoch || seq > state.lastSeq {
		return "", errBadCursor
	}
	if seq <= state.ackedSeq {
		return state.cursor(state.ackedSeq), nil
	}

	// Drop the handled messages and save the position.
	state.ackedSeq = seq
	state.unread = slices.DeleteFunc(slices.Clone(state.unread), func(msg unreadMessage) bool {
		return msg.seq <= seq
	})
	return state.cursor(seq), m.replaceLocked(&locked, state)
}

// unreadAfter returns the newest position, the number of unread messages after
// seq, and a channel that closes when the mailbox changes.
func (m *mailbox) unreadAfter(seq uint64) (lastSeq uint64, count int, changed <-chan struct{}) {
	// Count the messages the client has not acknowledged.
	locked := m.bcast.Lock()
	defer locked.Unlock()
	for i := range m.state.unread {
		if m.state.unread[i].seq > seq {
			count++
		}
	}
	return m.state.lastSeq, count, locked.WaitCh()
}

// replaceLocked saves state and then uses it. A failed write changes nothing.
func (m *mailbox) replaceLocked(locked *broadcast.Locked, state mailboxState) error {
	// Encode the unread messages with their positions.
	var arena fastjson.Arena
	unread := arena.NewArray()
	for i := range state.unread {
		item := duetmail.EncodeMessage(&arena, &state.unread[i].Message)
		item.Set("seq", newUint64(&arena, state.unread[i].seq))
		unread.SetArrayItem(i, item)
	}
	recent := arena.NewArray()
	for i, id := range state.recent {
		recent.SetArrayItem(i, arena.NewString(id))
	}

	// Encode the source.
	obj := arena.NewObject()
	obj.Set("room", arena.NewString(state.room))
	obj.Set("homeserver", arena.NewString(state.homeserver))

	// Add the positions and the messages.
	obj.Set("epoch", arena.NewString(state.epoch))
	obj.Set("since", arena.NewString(state.since))
	obj.Set("last_seq", newUint64(&arena, state.lastSeq))
	obj.Set("acked_seq", newUint64(&arena, state.ackedSeq))
	obj.Set("unread", unread)
	obj.Set("recent", recent)

	// Save them, then wake the waiting requests.
	if err := writeState(m.path, obj); err != nil {
		return errors.Wrap(err, "save mailbox")
	}
	m.state = state
	locked.Broadcast()
	return nil
}

// cursor returns the cursor of a position in this mailbox.
func (s *mailboxState) cursor(seq uint64) string {
	return s.epoch + "-" + strconv.FormatUint(seq, 10)
}

// parseCursor splits a cursor into the mailbox epoch and the position.
func parseCursor(cursor string) (epoch string, seq uint64, err error) {
	// Accept only the form that cursor writes.
	epoch, number, ok := strings.Cut(cursor, "-")
	if !ok || len(epoch) != 8 {
		return "", 0, errBadCursor
	}
	seq, err = strconv.ParseUint(number, 10, 64)
	if err != nil {
		return "", 0, errBadCursor
	}
	return epoch, seq, nil
}

// newUint64 returns the JSON number n.
func newUint64(arena *fastjson.Arena, n uint64) *fastjson.Value {
	return arena.NewNumberString(strconv.FormatUint(n, 10))
}
