// Package matrixtest is an in-memory stand-in for a Matrix homeserver with one
// room, for tests of the tools that use package matrixroom.
package matrixtest

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/aperturerobotics/util/broadcast"
)

// Room is the ID of the server's one room.
const Room = "!room:example.org"

// event is one message of the room.
type event struct {
	// id, sender and body are the fields a client reads.
	id, sender, body string
}

// Server is the stand-in homeserver.
type Server struct {
	// URL is the base URL of the server.
	URL string
	// PageLimit is the most events in one sync or one page of history.
	PageLimit int

	// bcast guards the fields below and wakes a waiting sync.
	bcast broadcast.Broadcast
	// passwords holds each account's password by user ID.
	passwords map[string]string
	// tokens holds the user ID of each open session by access token.
	tokens map[string]string
	// joined holds the members of the room.
	joined map[string]bool
	// events is the room's timeline.
	events []event
	// sends holds the event ID of each transaction.
	sends map[string]string
	// logins counts the login requests.
	logins int
	// down makes every request fail.
	down bool
	// dropSends makes that many sends fail after the event was stored.
	dropSends int
	// whoami replaces the user ID whoami reports, when set.
	whoami string
}

// NewServer starts a server that ends with ctx. The caller sets PageLimit, if
// at all, before the first request.
func NewServer(ctx context.Context) *Server {
	// Start with an empty room.
	s := &Server{
		PageLimit: 100,
		passwords: make(map[string]string),
		tokens:    make(map[string]string),
		joined:    make(map[string]bool),
		sends:     make(map[string]string),
	}

	// Serve until ctx ends.
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	s.URL = srv.URL
	context.AfterFunc(ctx, func() {
		srv.CloseClientConnections()
		srv.Close()
	})
	return s
}

// AddUser adds an account, as a member of the room when joined is set, and
// returns an access token for it.
func (s *Server) AddUser(userID, password string, joined bool) string {
	// Register the account and open its first session.
	locked := s.bcast.Lock()
	defer locked.Unlock()
	s.passwords[userID] = password
	s.joined[userID] = joined
	return s.openLocked(userID)
}

// openLocked opens a session for userID and returns its token.
func (s *Server) openLocked(userID string) string {
	token := fmt.Sprintf("token-%d-%s", len(s.tokens)+s.logins, userID)
	s.tokens[token] = userID
	return token
}

// Post adds a message from sender to the room and returns its event ID.
func (s *Server) Post(sender, body string) string {
	locked := s.bcast.Lock()
	defer locked.Unlock()
	return s.postLocked(&locked, sender, body)
}

// postLocked adds a message and wakes a waiting sync.
func (s *Server) postLocked(locked *broadcast.Locked, sender, body string) string {
	id := fmt.Sprintf("$event%d", len(s.events)+1)
	s.events = append(s.events, event{id: id, sender: sender, body: body})
	locked.Broadcast()
	return id
}

// Bodies returns the text of every message sender has sent.
func (s *Server) Bodies(sender string) []string {
	// Collect the sender's messages in order.
	locked := s.bcast.Lock()
	defer locked.Unlock()
	var bodies []string
	for _, ev := range s.events {
		if ev.sender == sender {
			bodies = append(bodies, ev.body)
		}
	}
	return bodies
}

// Sessions returns the number of open sessions of userID.
func (s *Server) Sessions(userID string) int {
	// Count the tokens that belong to the account.
	locked := s.bcast.Lock()
	defer locked.Unlock()
	count := 0
	for _, owner := range s.tokens {
		if owner == userID {
			count++
		}
	}
	return count
}

// Logins returns the number of login requests so far.
func (s *Server) Logins() int {
	locked := s.bcast.Lock()
	defer locked.Unlock()
	return s.logins
}

// SetDown makes every request fail, or work again.
func (s *Server) SetDown(down bool) {
	locked := s.bcast.Lock()
	defer locked.Unlock()
	s.down = down
	locked.Broadcast()
}

// DropSends makes the next count sends fail after they stored their event, as
// a lost answer does.
func (s *Server) DropSends(count int) {
	locked := s.bcast.Lock()
	defer locked.Unlock()
	s.dropSends = count
}

// SetWhoami makes whoami report userID for every token.
func (s *Server) SetWhoami(userID string) {
	locked := s.bcast.Lock()
	defer locked.Unlock()
	s.whoami = userID
}

// serve answers one request.
func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	// Read the body and the state every endpoint needs.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/_matrix/client/v3/")
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	locked := s.bcast.Lock()
	user, down := s.tokens[token], s.down
	locked.Unlock()

	// Refuse requests while down and requests without a session.
	if down {
		http.Error(w, "down", http.StatusBadGateway)
		return
	}
	if path == "login" {
		s.serveLogin(w, body)
		return
	}
	if user == "" {
		writeError(w, http.StatusUnauthorized, "M_UNKNOWN_TOKEN")
		return
	}

	// Pick the endpoint.
	room := "rooms/" + Room + "/"
	switch {
	case path == "account/whoami":
		s.serveWhoami(w, user)
	case path == "logout":
		s.serveLogout(w, token)
	case path == "joined_rooms":
		s.serveJoined(w, user)
	case path == room+"join":
		s.serveJoin(w, user)
	case path == "sync":
		s.serveSync(w, r)
	case path == room+"messages":
		s.serveHistory(w, r)
	case strings.HasPrefix(path, room+"send/m.room.message/"):
		s.serveSend(w, user, token+" "+path, body)
	default:
		writeError(w, http.StatusNotFound, "M_UNRECOGNIZED")
	}
}

// serveLogin opens a session for a password.
func (s *Server) serveLogin(w http.ResponseWriter, body []byte) {
	// Check the password.
	var parser fastjson.Parser
	v, _ := parser.ParseBytes(body)
	user := string(v.GetStringBytes("identifier", "user"))
	locked := s.bcast.Lock()
	defer locked.Unlock()
	s.logins++
	password, ok := s.passwords[user]
	if !ok || password != string(v.GetStringBytes("password")) {
		writeError(w, http.StatusForbidden, "M_FORBIDDEN")
		return
	}

	// Return the session.
	var arena fastjson.Arena
	obj := arena.NewObject()
	obj.Set("user_id", arena.NewString(user))
	obj.Set("device_id", arena.NewString("DEVICE"))
	obj.Set("access_token", arena.NewString(s.openLocked(user)))
	_, _ = w.Write(obj.MarshalTo(nil))
}

// serveWhoami returns the owner of the session.
func (s *Server) serveWhoami(w http.ResponseWriter, user string) {
	// Report the replacement when a test has set one.
	locked := s.bcast.Lock()
	defer locked.Unlock()
	if s.whoami != "" {
		user = s.whoami
	}
	var arena fastjson.Arena
	obj := arena.NewObject()
	obj.Set("user_id", arena.NewString(user))
	_, _ = w.Write(obj.MarshalTo(nil))
}

// serveLogout closes the session.
func (s *Server) serveLogout(w http.ResponseWriter, token string) {
	locked := s.bcast.Lock()
	defer locked.Unlock()
	delete(s.tokens, token)
	_, _ = io.WriteString(w, "{}")
}

// serveJoined lists the rooms user has joined.
func (s *Server) serveJoined(w http.ResponseWriter, user string) {
	locked := s.bcast.Lock()
	defer locked.Unlock()
	if s.joined[user] {
		_, _ = io.WriteString(w, `{"joined_rooms":["`+Room+`"]}`)
		return
	}
	_, _ = io.WriteString(w, `{"joined_rooms":[]}`)
}

// serveJoin adds user to the room.
func (s *Server) serveJoin(w http.ResponseWriter, user string) {
	locked := s.bcast.Lock()
	defer locked.Unlock()
	s.joined[user] = true
	_, _ = io.WriteString(w, `{"room_id":"`+Room+`"}`)
}

// serveSync waits for messages after since and returns the newest page.
func (s *Server) serveSync(w http.ResponseWriter, r *http.Request) {
	// Wait for a message, the timeout or an outage.
	since := position(r, "since")
	millis, _ := strconv.Atoi(r.URL.Query().Get("timeout"))
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(millis)*time.Millisecond)
	defer cancel()
	_ = s.bcast.Wait(ctx, func(func(), func() <-chan struct{}) (bool, error) {
		return len(s.events) > since || s.down, nil
	})

	// Return the newest page, marked as limited when it leaves a gap.
	locked := s.bcast.Lock()
	defer locked.Unlock()
	if s.down {
		http.Error(w, "down", http.StatusBadGateway)
		return
	}
	var arena fastjson.Arena
	root := arena.NewObject()
	root.Set("next_batch", arena.NewString(token(len(s.events))))
	if first := max(since, len(s.events)-s.PageLimit); first < len(s.events) {
		timeline := arena.NewObject()
		timeline.Set("limited", arena.NewFalse())
		if first > since {
			timeline.Set("limited", arena.NewTrue())
		}
		timeline.Set("prev_batch", arena.NewString(token(first)))
		timeline.Set("events", encodeEvents(&arena, s.events[first:]))
		room := arena.NewObject()
		room.Set("timeline", timeline)
		join := arena.NewObject()
		join.Set(Room, room)
		rooms := arena.NewObject()
		rooms.Set("join", join)
		root.Set("rooms", rooms)
	}
	_, _ = w.Write(root.MarshalTo(nil))
}

// serveHistory returns one page of messages before from, newest first.
func (s *Server) serveHistory(w http.ResponseWriter, r *http.Request) {
	// Cut the page.
	from, to := position(r, "from"), position(r, "to")
	locked := s.bcast.Lock()
	defer locked.Unlock()
	first := max(to, from-s.PageLimit)
	page := make([]event, 0, s.PageLimit)
	for i := from - 1; i >= first; i-- {
		page = append(page, s.events[i])
	}

	// Leave out the end token on the last page.
	var arena fastjson.Arena
	root := arena.NewObject()
	root.Set("chunk", encodeEvents(&arena, page))
	if first > to {
		root.Set("end", arena.NewString(token(first)))
	}
	_, _ = w.Write(root.MarshalTo(nil))
}

// serveSend stores a message once for each transaction.
func (s *Server) serveSend(w http.ResponseWriter, user, txn string, body []byte) {
	// Store the message unless the transaction is known.
	var parser fastjson.Parser
	v, _ := parser.ParseBytes(body)
	locked := s.bcast.Lock()
	defer locked.Unlock()
	id, ok := s.sends[txn]
	if !ok {
		id = s.postLocked(&locked, user, string(v.GetStringBytes("body")))
		s.sends[txn] = id
	}

	// Lose the answer when asked to.
	if s.dropSends > 0 {
		s.dropSends--
		http.Error(w, "lost", http.StatusGatewayTimeout)
		return
	}
	_, _ = io.WriteString(w, `{"event_id":"`+id+`"}`)
}

// encodeEvents returns the JSON array of events.
func encodeEvents(arena *fastjson.Arena, events []event) *fastjson.Value {
	list := arena.NewArray()
	for i, ev := range events {
		content := arena.NewObject()
		content.Set("msgtype", arena.NewString("m.text"))
		content.Set("body", arena.NewString(ev.body))
		obj := arena.NewObject()
		obj.Set("type", arena.NewString("m.room.message"))
		obj.Set("event_id", arena.NewString(ev.id))
		obj.Set("sender", arena.NewString(ev.sender))
		obj.Set("origin_server_ts", arena.NewNumberInt(1798700000000+i))
		obj.Set("content", content)
		list.SetArrayItem(i, obj)
	}
	return list
}

// token returns the position after the first n events.
func token(n int) string { return "s" + strconv.Itoa(n) }

// position reads the position in a query parameter, 0 when it is missing.
func position(r *http.Request, name string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Query().Get(name), "s"))
	return n
}

// writeError answers with a Matrix error.
func writeError(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `{"errcode":"`+code+`","error":"refused"}`)
}
