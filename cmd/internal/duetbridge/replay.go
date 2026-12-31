package duetbridge

import (
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/cmd/internal/duetmail"
)

// maxReplayEntries bounds the nonces remembered at one time. A nonce is kept
// for two minutes at most, so this allows a steady 34 requests a second.
const maxReplayEntries = 4096

var (
	// errReplayed reports a nonce that was accepted before.
	errReplayed = errors.New("this request was already accepted")
	// errReplayFull reports that no further nonce fits the window.
	errReplayFull = errors.New("too many requests in the last two minutes")
)

// usedNonce is an accepted request that could still be replayed.
type usedNonce struct {
	// id is the signer's peer ID and the nonce.
	id string
	// expiresAt is when the signing time falls out of range.
	expiresAt time.Time
}

// replayWindow remembers accepted requests until their signing time is out of
// range. It saves each one before the request takes effect, so a restart does
// not reopen the window.
type replayWindow struct {
	// path is the state file.
	path string
	// clock returns the current time.
	clock func() time.Time
	// mtx guards used.
	mtx sync.Mutex
	// used holds the accepted requests in the order they arrived.
	used []usedNonce
}

// openReplayWindow loads the accepted requests saved at path.
func openReplayWindow(path string, clock func() time.Time) (*replayWindow, error) {
	// Read the saved window.
	v, err := readState(path)
	if err != nil {
		return nil, err
	}
	w := &replayWindow{path: path, clock: clock}
	for _, item := range v.GetArray("used") {
		w.used = append(w.used, usedNonce{
			id:        duetmail.String(item, "id"),
			expiresAt: time.Unix(item.GetInt64("expires_at"), 0),
		})
	}
	return w, nil
}

// accept records the request of auth, or refuses it as a repeat. When the
// window is full it refuses new requests rather than forgetting one that could
// still be replayed.
func (w *replayWindow) accept(auth *duetmail.Auth) error {
	// Drop the requests whose signing time alone now rules them out.
	w.mtx.Lock()
	defer w.mtx.Unlock()
	now := w.clock()
	used := slices.DeleteFunc(slices.Clone(w.used), func(u usedNonce) bool {
		return now.After(u.expiresAt)
	})

	// Refuse a repeat and a full window.
	id := auth.Peer.String() + " " + auth.Nonce
	if slices.ContainsFunc(used, func(u usedNonce) bool { return u.id == id }) {
		return errReplayed
	}
	if len(used) >= maxReplayEntries {
		return errReplayFull
	}

	// Add this request and encode the window.
	used = append(used, usedNonce{id: id, expiresAt: auth.Time.Add(duetmail.MaxClockSkew)})
	var arena fastjson.Arena
	list := arena.NewArray()
	for i, u := range used {
		item := arena.NewObject()
		item.Set("id", arena.NewString(u.id))
		item.Set("expires_at", newInt64(&arena, u.expiresAt.Unix()))
		list.SetArrayItem(i, item)
	}

	// Write the file, then use the new window.
	obj := arena.NewObject()
	obj.Set("used", list)
	if err := writeState(w.path, obj); err != nil {
		return errors.Wrap(err, "save replay window")
	}
	w.used = used
	return nil
}

// newInt64 returns the JSON number n.
func newInt64(arena *fastjson.Arena, n int64) *fastjson.Value {
	return arena.NewNumberString(strconv.FormatInt(n, 10))
}
