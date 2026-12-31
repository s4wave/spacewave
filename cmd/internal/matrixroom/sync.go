package matrixroom

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
)

const (
	// pageLimit is the number of events asked for in one page.
	pageLimit = 100
	// maxEmptyPages ends a backfill whose homeserver keeps returning new
	// tokens with no events.
	maxEmptyPages = 100
)

// ErrNotJoined reports that the account is no longer in the room.
var ErrNotJoined = errors.New("the Matrix account has not joined the room")

// Event is one m.room.message event.
type Event struct {
	// ID is the Matrix event ID.
	ID string
	// Sender is the full Matrix user ID of the sender.
	Sender string
	// MsgType is the content msgtype, such as m.text.
	MsgType string
	// Body is the plain-text body.
	Body string
	// Time is when the sender's homeserver received the event.
	Time time.Time
}

// Sync waits up to wait for messages in roomID after since. It returns them
// oldest first with the position to pass next. When the homeserver caps the
// timeline, Sync pages back over the gap, and an error there returns no
// position, so the caller retries from since and loses nothing. An empty since
// returns the room's latest messages.
func (c *Client) Sync(ctx context.Context, roomID, since string, wait time.Duration) ([]Event, string, error) {
	// Ask for this room's messages only, so nothing else ends the wait.
	query := url.Values{}
	query.Set("timeout", strconv.FormatInt(wait.Milliseconds(), 10))
	query.Set("filter", syncFilter(roomID))
	if since != "" {
		query.Set("since", since)
	}

	// Send it, and return no position when the account has left the room.
	v, err := c.do(ctx, http.MethodGet, "/_matrix/client/v3/sync", query, nil)
	if err != nil {
		return nil, "", errors.Wrap(err, "sync")
	}
	next := string(v.GetStringBytes("next_batch"))
	if next == "" {
		return nil, "", errors.New("sync returned no next_batch")
	}
	if v.Get("rooms", "leave", roomID) != nil {
		return nil, "", ErrNotJoined
	}

	// Fill the gap before a capped timeline. The end of the sync is a valid
	// start when the homeserver leaves out prev_batch.
	timeline := v.Get("rooms", "join", roomID, "timeline")
	var values []*fastjson.Value
	if since != "" && timeline.GetBool("limited") {
		from := string(timeline.GetStringBytes("prev_batch"))
		if from == "" {
			from = next
		}
		values, err = c.backfill(ctx, roomID, from, since)
		if err != nil {
			return nil, "", errors.Wrap(err, "sync backfill")
		}
	}

	// Append the timeline after the gap.
	values = append(values, timeline.GetArray("events")...)
	return parseEvents(values), next, nil
}

// backfill pages back from one position to since and returns the events
// oldest first.
func (c *Client) backfill(ctx context.Context, roomID, from, since string) ([]*fastjson.Value, error) {
	// Walk back until since or the start of the history. A page may be empty
	// while older ones remain, and a homeserver may repeat its last token.
	var newestFirst []*fastjson.Value
	seen := make(map[string]struct{})
	for empty := 0; from != "" && from != since && empty < maxEmptyPages; {
		// Stop at a token this walk has already used.
		if _, ok := seen[from]; ok {
			break
		}
		seen[from] = struct{}{}

		// Read the page before the token.
		query := url.Values{}
		query.Set("dir", "b")
		query.Set("from", from)
		query.Set("to", since)
		query.Set("limit", strconv.Itoa(pageLimit))
		v, err := c.do(ctx, http.MethodGet, roomPath(roomID, "messages"), query, nil)
		if err != nil {
			return nil, err
		}

		// Keep its events and move to the page before it.
		chunk := v.GetArray("chunk")
		newestFirst = append(newestFirst, chunk...)
		empty++
		if len(chunk) != 0 {
			empty = 0
		}
		from = string(v.GetStringBytes("end"))
	}

	// Return the walk in the order the messages were sent.
	slices.Reverse(newestFirst)
	return newestFirst, nil
}

// syncFilter encodes the filter that leaves only roomID's messages in a sync.
func syncFilter(roomID string) string {
	// Build a filter section that matches no event.
	var arena fastjson.Arena
	none := func() *fastjson.Value {
		// Exclude every type by the wildcard.
		all := arena.NewArray()
		all.SetArrayItem(0, arena.NewString("*"))
		section := arena.NewObject()
		section.Set("not_types", all)
		return section
	}

	// Select the messages of the room's timeline.
	types := arena.NewArray()
	types.SetArrayItem(0, arena.NewString("m.room.message"))
	timeline := arena.NewObject()
	timeline.Set("types", types)
	timeline.Set("limit", arena.NewNumberInt(pageLimit))

	// Limit the room section to the one room and to that timeline.
	rooms := arena.NewArray()
	rooms.SetArrayItem(0, arena.NewString(roomID))
	room := arena.NewObject()
	room.Set("rooms", rooms)
	room.Set("timeline", timeline)
	room.Set("state", none())
	room.Set("ephemeral", none())
	room.Set("account_data", none())

	// Leave out the sections outside rooms.
	root := arena.NewObject()
	root.Set("room", room)
	root.Set("presence", none())
	root.Set("account_data", none())
	return string(root.MarshalTo(nil))
}

// parseEvents reads the messages among values, dropping repeats, redacted
// messages and events of other types.
func parseEvents(values []*fastjson.Value) []Event {
	// A backfill page may overlap the timeline it leads up to.
	var events []Event
	seen := make(map[string]struct{}, len(values))
	for _, v := range values {
		// Skip what is not a new message with content.
		id := string(v.GetStringBytes("event_id"))
		msgType := string(v.GetStringBytes("content", "msgtype"))
		if string(v.GetStringBytes("type")) != "m.room.message" || id == "" || msgType == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}

		// Keep the fields a reader needs.
		events = append(events, Event{
			ID:      id,
			Sender:  string(v.GetStringBytes("sender")),
			MsgType: msgType,
			Body:    string(v.GetStringBytes("content", "body")),
			Time:    time.UnixMilli(v.GetInt64("origin_server_ts")).UTC(),
		})
	}
	return events
}
