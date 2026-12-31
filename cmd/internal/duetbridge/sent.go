package duetbridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"sync"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/cmd/internal/duetmail"
	"github.com/s4wave/spacewave/net/peer"
)

// maxSentRecords bounds the sends remembered for a repeat.
const maxSentRecords = 1000

// errSendConflict reports a client message ID used for another text.
var errSendConflict = errors.New("this client_msg_id was used for another text")

// sentRecord is a send the client asked for.
type sentRecord struct {
	// id is the Matrix transaction ID, derived from the client's message ID.
	id string
	// textHash is the SHA-256 of the text, in hex.
	textHash string
	// eventID is the resulting event, empty until the homeserver confirms it.
	eventID string
}

// sentLog makes a send safe to repeat. It saves a send before the homeserver
// sees it and again with the event it became. A repeat of a confirmed send
// returns the saved event. A repeat of an unconfirmed one reuses the Matrix
// transaction ID, which the homeserver recognizes.
type sentLog struct {
	// path is the state file.
	path string
	// mtx guards the fields below. It is not held while a send runs.
	mtx sync.Mutex
	// records holds the sends, oldest first.
	records []sentRecord
	// running holds a channel for each send in progress, closed at its end.
	running map[string]chan struct{}
}

// openSentLog loads the sends saved at path.
func openSentLog(path string) (*sentLog, error) {
	// Read the saved records.
	v, err := readState(path)
	if err != nil {
		return nil, err
	}
	l := &sentLog{path: path, running: make(map[string]chan struct{})}
	for _, item := range v.GetArray("sent") {
		l.records = append(l.records, sentRecord{
			id:       duetmail.String(item, "id"),
			textHash: duetmail.String(item, "text_sha256"),
			eventID:  duetmail.String(item, "event_id"),
		})
	}
	return l, nil
}

// send runs post once for a client message ID and returns its event ID. The
// repeat result reports that an earlier request already sent the message.
func (l *sentLog) send(
	ctx context.Context,
	from peer.ID,
	clientMsgID, text string,
	post func(ctx context.Context, txnID string) (string, error),
) (eventID string, repeat bool, err error) {
	// Derive the transaction ID, which separates the IDs of different keys.
	idSum := sha256.Sum256([]byte(from.String() + "\n" + clientMsgID))
	textSum := sha256.Sum256([]byte(text))
	want := sentRecord{id: hex.EncodeToString(idSum[:]), textHash: hex.EncodeToString(textSum[:])}

	// Claim the send, waiting for a request that is already running it.
	for {
		eventID, running, err := l.claim(want)
		if err != nil || eventID != "" {
			return eventID, eventID != "", err
		}
		if running == nil {
			break
		}
		select {
		case <-ctx.Done():
			return "", false, ctx.Err()
		case <-running:
		}
	}

	// Post the message and save the event it became. A failed save is not a
	// failed send, and the next repeat gets the same event from Matrix.
	eventID, err = post(ctx, want.id)
	want.eventID = eventID
	saveErr := l.finish(want, err == nil)
	if err != nil {
		return "", false, err
	}
	return eventID, false, saveErr
}

// claim returns the event of a confirmed send, the channel of a running one, or
// neither after it has marked the send as running for the caller.
func (l *sentLog) claim(want sentRecord) (eventID string, running <-chan struct{}, err error) {
	// Return an earlier send of this ID, refusing another text.
	l.mtx.Lock()
	defer l.mtx.Unlock()
	i := slices.IndexFunc(l.records, func(r sentRecord) bool { return r.id == want.id })
	if i >= 0 && l.records[i].textHash != want.textHash {
		return "", nil, errSendConflict
	}
	if i >= 0 && l.records[i].eventID != "" {
		return l.records[i].eventID, nil, nil
	}
	if ch, ok := l.running[want.id]; ok {
		return "", ch, nil
	}

	// Save a new send before the homeserver can see it.
	if i < 0 {
		if err := l.saveLocked(append(slices.Clone(l.records), want)); err != nil {
			return "", nil, err
		}
	}
	l.running[want.id] = make(chan struct{})
	return "", nil, nil
}

// finish ends a running send and saves its event when it was confirmed.
func (l *sentLog) finish(done sentRecord, confirmed bool) error {
	// Let a waiting repeat go on, whatever the outcome.
	l.mtx.Lock()
	defer l.mtx.Unlock()
	close(l.running[done.id])
	delete(l.running, done.id)
	if !confirmed {
		return nil
	}

	// Save the event with the record. Later sends may have pushed it out.
	records := slices.Clone(l.records)
	i := slices.IndexFunc(records, func(r sentRecord) bool { return r.id == done.id })
	if i < 0 {
		return nil
	}
	records[i] = done
	return l.saveLocked(records)
}

// saveLocked saves the newest records and then uses them.
func (l *sentLog) saveLocked(records []sentRecord) error {
	// Forget the oldest sends beyond the bound.
	if extra := len(records) - maxSentRecords; extra > 0 {
		records = records[extra:]
	}

	// Encode and save the rest.
	var arena fastjson.Arena
	list := arena.NewArray()
	for i, r := range records {
		item := arena.NewObject()
		item.Set("id", arena.NewString(r.id))
		item.Set("text_sha256", arena.NewString(r.textHash))
		item.Set("event_id", arena.NewString(r.eventID))
		list.SetArrayItem(i, item)
	}
	obj := arena.NewObject()
	obj.Set("sent", list)
	if err := writeState(l.path, obj); err != nil {
		return errors.Wrap(err, "save sent messages")
	}
	l.records = records
	return nil
}
