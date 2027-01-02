package spacewave_chat

import (
	"context"
	"errors"
	"testing"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	chat_rpc "github.com/s4wave/spacewave/sdk/chat/rpc"
)

// errChatLookup is a read failure of the World under a chat operation.
var errChatLookup = errors.New("chat lookup failure")

// chatLookupFailWorld is a WorldState whose object lookups fail to read.
type chatLookupFailWorld struct {
	world.WorldState
}

// GetObject fails as a storage read does.
func (chatLookupFailWorld) GetObject(context.Context, string) (world.ObjectState, bool, error) {
	return nil, false, errChatLookup
}

// GetObjectBodiesBatchPage fails as a storage read does.
func (chatLookupFailWorld) GetObjectBodiesBatchPage(context.Context, []string, int) ([]*world.ObjectBody, uint32, uint64, error) {
	return nil, 0, 0, errChatLookup
}

// TestSendChatMessageRefusals pins that a send the channel and the request
// decide against is a *world.OpRefusedError with sysErr false, and that a
// failed read of the channel is a system error that waits.
func TestSendChatMessageRefusals(t *testing.T) {
	// Create a channel and bind the replay author.
	ctx := world.WithOperationPerson(t.Context(), "person")
	tb := world_testbed.MustDefault(t, ctx)
	ws := world.NewEngineWorldState(tb.Engine, true)
	device := tb.Volume.GetPeerID()
	if _, _, err := ws.ApplyWorldOp(ctx, &CreateChatChannelOp{
		ObjectKey: GeneralChannelKey, Name: "General", Timestamp: timestamppb.Now(),
	}, device); err != nil {
		t.Fatal(err)
	}

	// Apply each send in a write transaction that is discarded, on the World
	// wrap returns when it is set.
	send := func(key string, req *chat_rpc.SendMessageRequest, wrap func(world.WorldState) world.WorldState) (bool, error) {
		tx, err := tb.Engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		var target world.WorldState = tx
		if wrap != nil {
			target = wrap(tx)
		}
		op := &SendChatMessageOp{ObjectKey: key, Request: req, Timestamp: timestamppb.Now()}
		return op.ApplyWorldOp(ctx, nil, target, device)
	}

	// Each request the channel or its own fields rule out is a typed refusal.
	content := func(c *ChatMessageContent) *chat_rpc.SendMessageRequest {
		return &chat_rpc.SendMessageRequest{TransactionId: "a", Content: c}
	}
	refused := map[string]struct {
		key string
		req *chat_rpc.SendMessageRequest
	}{
		"missing channel":    {"chat/missing", &chat_rpc.SendMessageRequest{Text: "hi", TransactionId: "a"}},
		"text and content":   {GeneralChannelKey, &chat_rpc.SendMessageRequest{Text: "hi", TransactionId: "a", Content: &ChatMessageContent{Content: &ChatMessageContent_Text{Text: "x"}}}},
		"invalid author":     {GeneralChannelKey, &chat_rpc.SendMessageRequest{Text: "hi", TransactionId: "a", Author: "not a label"}},
		"no transaction id":  {GeneralChannelKey, &chat_rpc.SendMessageRequest{Text: "hi"}},
		"state without type": {GeneralChannelKey, content(&ChatMessageContent{Content: &ChatMessageContent_StateChange{StateChange: &ChatStateChange{ContentJson: `{}`}}})},
		"state not JSON":     {GeneralChannelKey, content(&ChatMessageContent{Content: &ChatMessageContent_StateChange{StateChange: &ChatStateChange{Type: "m.room.topic", ContentJson: `{`}}})},
		"event without type": {GeneralChannelKey, content(&ChatMessageContent{Content: &ChatMessageContent_Event{Event: &ChatEvent{ContentJson: `{}`}}})},
	}
	for name, c := range refused {
		sysErr, err := send(c.key, c.req, nil)
		if sysErr || !world.IsOpRefusedError(err) {
			t.Errorf("%s: sysErr=%v err=%v, want a typed refusal", name, sysErr, err)
		}
	}

	// A send with no resolved person is a typed refusal.
	op := &SendChatMessageOp{ObjectKey: GeneralChannelKey, Request: &chat_rpc.SendMessageRequest{Text: "hi", TransactionId: "a"}, Timestamp: timestamppb.Now()}
	sysErr, err := op.ApplyWorldOp(t.Context(), nil, ws, device)
	if sysErr || !world.IsOpRefusedError(err) || !errors.Is(err, ErrChatAuthorIdentityRequired) {
		t.Errorf("no person: sysErr=%v err=%v, want a typed refusal", sysErr, err)
	}

	// A failed read of the channel is a system error that waits.
	failLookup := func(ws world.WorldState) world.WorldState { return chatLookupFailWorld{ws} }
	sysErr, err = send(GeneralChannelKey, &chat_rpc.SendMessageRequest{Text: "hi", TransactionId: "a"}, failLookup)
	if !sysErr || !errors.Is(err, errChatLookup) || world.IsOpRefusedError(err) {
		t.Errorf("lookup failure: sysErr=%v err=%v, want the untyped read failure", sysErr, err)
	}
}

// TestChatChannelOpRefusals pins that the operations that change a channel
// beside a send refuse what the operation or the World rules out, and wait
// when the World fails to read.
func TestChatChannelOpRefusals(t *testing.T) {
	// Create a channel and apply as a person who owns the Space.
	ctx := world.WithOperationOwner(world.WithOperationPerson(t.Context(), "person"), true)
	tb := world_testbed.MustDefault(t, ctx)
	ws := world.NewEngineWorldState(tb.Engine, true)
	device := tb.Volume.GetPeerID()
	if _, _, err := ws.ApplyWorldOp(ctx, &CreateChatChannelOp{
		ObjectKey: GeneralChannelKey, Name: "General", Timestamp: timestamppb.Now(),
	}, device); err != nil {
		t.Fatal(err)
	}

	// Apply each operation in a write transaction that is discarded, on a World
	// whose lookups fail when fail is set.
	apply := func(ctx context.Context, op world.Operation, fail bool) (bool, error) {
		tx, err := tb.Engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		var target world.WorldState = tx
		if fail {
			target = chatLookupFailWorld{tx}
		}
		return op.ApplyWorldOp(ctx, nil, target, device)
	}

	// Each operation is refused when it is empty and when its object is
	// missing, and waits when the lookup fails.
	messageKey := func(channel string) string { return channel + "/message/00000000000000000001" }
	ops := map[string]func(channel string) world.Operation{
		"attach envelope": func(channel string) world.Operation {
			return &AttachChatEnvelopeOp{ObjectKey: channel, MessageKey: messageKey(channel), Envelope: &ChatEnvelope{Id: "$a", Data: []byte(`{}`)}}
		},
		"update moderators": func(channel string) world.Operation {
			return &UpdateChatModeratorsOp{ObjectKey: channel, Add: []string{"carol"}}
		},
		"update read position": func(channel string) world.Operation {
			return &UpdateChatReadPositionOp{ObjectKey: channel, Timestamp: timestamppb.Now()}
		},
	}
	empty := map[string]world.Operation{
		"attach envelope":      &AttachChatEnvelopeOp{},
		"update moderators":    &UpdateChatModeratorsOp{},
		"update read position": &UpdateChatReadPositionOp{},
	}
	for name, build := range ops {
		for what, op := range map[string]world.Operation{"empty": empty[name], "missing object": build("chat/channel/missing")} {
			sysErr, err := apply(ctx, op, false)
			if sysErr || !world.IsOpRefusedError(err) {
				t.Errorf("%s, %s: sysErr=%v err=%v, want a typed refusal", name, what, sysErr, err)
			}
		}
		sysErr, err := apply(ctx, build(GeneralChannelKey), true)
		if !sysErr || !errors.Is(err, errChatLookup) || world.IsOpRefusedError(err) {
			t.Errorf("%s, lookup failure: sysErr=%v err=%v, want the untyped read failure", name, sysErr, err)
		}
	}

	// A receipt past the last message is refused too.
	past := &UpdateChatReadPositionOp{ObjectKey: GeneralChannelKey, NextIndex: 5, Timestamp: timestamppb.Now()}
	if sysErr, err := apply(ctx, past, false); sysErr || !world.IsOpRefusedError(err) {
		t.Errorf("receipt past the end: sysErr=%v err=%v, want a typed refusal", sysErr, err)
	}

	// Only an owner changes the moderators.
	writer := world.WithOperationOwner(ctx, false)
	sysErr, err := apply(writer, ops["update moderators"](GeneralChannelKey), false)
	if sysErr || !world.IsOpRefusedError(err) || !errors.Is(err, ErrChatModeratorsForbidden) {
		t.Errorf("writer changes moderators: sysErr=%v err=%v, want a typed refusal", sysErr, err)
	}
}
