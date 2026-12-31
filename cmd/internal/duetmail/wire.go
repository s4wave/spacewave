package duetmail

import (
	"net/netip"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
)

const (
	// BasePath is the path every page and endpoint of the bridge is under.
	BasePath = "/duet"
	// PairPath accepts a pairing request and reports on it.
	PairPath = "/api/pair"
	// MessagesPath returns new messages and accepts one to send.
	MessagesPath = "/api/messages"
	// AckPath saves the read position.
	AckPath = "/api/ack"
	// MaxWait is the longest a request may wait for news. It stays under the
	// 100 seconds after which Cloudflare gives up on an answer.
	MaxWait = 55 * time.Second
	// MaxTextBytes bounds one sent message, under the 64 KiB Matrix allows for
	// a whole event.
	MaxTextBytes = 60000
	// MaxClientMsgIDBytes bounds the ID a client gives a message.
	MaxClientMsgIDBytes = 128
)

// The codes an error answer carries.
const (
	// CodeBadRequest reports a request that no retry can fix.
	CodeBadRequest = "bad_request"
	// CodeBadTime reports a signing time too far from the server's clock.
	CodeBadTime = "bad_time"
	// CodeBadSignature reports a signature that does not cover the request.
	CodeBadSignature = "bad_signature"
	// CodeReplayed reports a nonce the server has already accepted.
	CodeReplayed = "replayed"
	// CodeNotPaired reports a key that is unknown, revoked or expired.
	CodeNotPaired = "not_paired"
	// CodeNoRequest reports a pairing request that expired or never existed.
	CodeNoRequest = "no_request"
	// CodeRateLimited reports too many requests.
	CodeRateLimited = "rate_limited"
	// CodeConflict reports a client message ID used for another text.
	CodeConflict = "conflict"
	// CodeTooLarge reports a message over the size limit.
	CodeTooLarge = "too_large"
	// CodeUnavailable reports a failure that a later retry may not meet.
	CodeUnavailable = "unavailable"
)

// The states of a pairing request.
const (
	// PairPending waits for the admin.
	PairPending = "pending"
	// PairApproved means the key is paired.
	PairApproved = "approved"
	// PairRejected means the admin turned the request down.
	PairRejected = "rejected"
)

// Message is one message from the room.
type Message struct {
	// Cursor is the position just after this message.
	Cursor string
	// EventID is the Matrix event ID.
	EventID string
	// Sender is the full Matrix user ID of the sender.
	Sender string
	// MsgType is the Matrix msgtype, such as m.text.
	MsgType string
	// Body is the plain text.
	Body string
	// Time is when the homeserver received the message.
	Time time.Time
}

// Batch is the answer to a request for messages.
type Batch struct {
	// Cursor is the position after the last message, or the position asked
	// for when there is none.
	Cursor string
	// Connected reports whether the bridge is reading the Matrix room.
	Connected bool
	// Messages holds the messages, oldest first.
	Messages []Message
}

// PairStatus is the state of a pairing request.
type PairStatus struct {
	// Status is one of the pairing states.
	Status string
	// Code is what the admin compares with the client's output.
	Code string
	// ExpiresAt is when a pending request, or an approved key, expires.
	ExpiresAt time.Time
}

// EncodeMessage returns the JSON object of m.
func EncodeMessage(arena *fastjson.Arena, m *Message) *fastjson.Value {
	// Set every field, so a reader can rely on each one.
	obj := arena.NewObject()
	obj.Set("cursor", arena.NewString(m.Cursor))
	obj.Set("event_id", arena.NewString(m.EventID))
	obj.Set("sender", arena.NewString(m.Sender))
	obj.Set("msgtype", arena.NewString(m.MsgType))
	obj.Set("body", arena.NewString(m.Body))
	obj.Set("time", arena.NewString(FormatTime(m.Time)))
	return obj
}

// DecodeMessage reads a message that EncodeMessage wrote.
func DecodeMessage(v *fastjson.Value) (Message, error) {
	// Require the fields that identify the message.
	at, err := time.Parse(time.RFC3339Nano, String(v, "time"))
	if err != nil {
		return Message{}, errors.New("message has no valid time")
	}
	m := Message{
		Cursor:  String(v, "cursor"),
		EventID: String(v, "event_id"),
		Sender:  String(v, "sender"),
		MsgType: String(v, "msgtype"),
		Body:    String(v, "body"),
		Time:    at,
	}
	if m.Cursor == "" || m.EventID == "" {
		return Message{}, errors.New("message has no cursor or event_id")
	}
	return m, nil
}

// MarshalJSON returns the JSON object of the batch on one line.
func (b *Batch) MarshalJSON() ([]byte, error) {
	// Encode the messages in order.
	var arena fastjson.Arena
	messages := arena.NewArray()
	for i := range b.Messages {
		messages.SetArrayItem(i, EncodeMessage(&arena, &b.Messages[i]))
	}

	// Add the position and the state of the bridge.
	obj := arena.NewObject()
	obj.Set("cursor", arena.NewString(b.Cursor))
	obj.Set("matrix_connected", Bool(&arena, b.Connected))
	obj.Set("messages", messages)
	return obj.MarshalTo(nil), nil
}

// DecodeBatch reads a batch that MarshalJSON wrote.
func DecodeBatch(v *fastjson.Value) (*Batch, error) {
	// Decode each message.
	batch := &Batch{Cursor: String(v, "cursor"), Connected: v.GetBool("matrix_connected")}
	for _, item := range v.GetArray("messages") {
		m, err := DecodeMessage(item)
		if err != nil {
			return nil, err
		}
		batch.Messages = append(batch.Messages, m)
	}
	return batch, nil
}

// Bool returns the JSON value of b.
func Bool(arena *fastjson.Arena, b bool) *fastjson.Value {
	if b {
		return arena.NewTrue()
	}
	return arena.NewFalse()
}

// String returns the string at keys in v, or an empty one.
func String(v *fastjson.Value, keys ...string) string {
	return string(v.GetStringBytes(keys...))
}

// FormatTime writes t in the one form the protocol uses, or an empty string
// for the zero time.
func FormatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// IsLoopback reports whether host names this machine only.
func IsLoopback(host string) bool {
	addr, err := netip.ParseAddr(host)
	return host == "localhost" || (err == nil && addr.IsLoopback())
}
