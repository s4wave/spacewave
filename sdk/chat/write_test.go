package spacewave_chat

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/world"
	db_world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	spacewave_chat_rpc "github.com/s4wave/spacewave/sdk/chat/rpc"
)

// supersedingEngine refuses the next commit of a write as superseded, as a
// Space does when a removal replaces its block key while the write is built.
type supersedingEngine struct {
	world.Engine
	// refuse is set until a commit was refused.
	refuse bool
}

// NewTransaction opens a transaction whose commit the engine may refuse.
func (e *supersedingEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil || !write {
		return tx, err
	}
	return &supersededTx{Tx: tx, engine: e}, nil
}

// supersededTx discards its change when the engine refuses it.
type supersededTx struct {
	world.Tx
	engine *supersedingEngine
}

// Commit commits nothing and reports a supersession the first time.
func (t *supersededTx) Commit(ctx context.Context) error {
	if t.engine.refuse {
		t.engine.refuse = false
		t.Discard()
		return world.ErrSuperseded
	}
	return t.Tx.Commit(ctx)
}

// TestChatWritesRerunWhenSuperseded checks that each chat write whose commit
// another World change superseded runs again and applies once, and that a write
// which changes nothing commits nothing.
func TestChatWritesRerunWhenSuperseded(t *testing.T) {
	// Open a channel as its owner over an engine that refuses a commit on
	// demand.
	ctx := t.Context()
	tb, err := db_world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ws := world.NewEngineWorldState(tb.Engine, true)
	createChatChannel(t, ctx, ws, GeneralChannelKey, "General")
	engine := &supersedingEngine{Engine: tb.Engine}
	resource := newChatResourceForRole(t, ws, engine, GeneralChannelKey, "alice", "alice", true)
	t.Cleanup(resource.Close)
	channel := func() *ChatChannel {
		channel, err := world.LookupObjectBody[ChatChannel](ctx, ws, GeneralChannelKey)
		if err != nil {
			t.Fatal(err)
		}
		return channel
	}
	next := channel().GetMessageCount() + 1

	// Run each write twice: its first commit is superseded, and the repeat
	// changes nothing.
	var messageKey string
	writes := []struct {
		name string
		run  func() error
	}{
		{"send", func() error {
			sent, err := resource.SendMessage(ctx, &spacewave_chat_rpc.SendMessageRequest{Text: "hello", TransactionId: "device/1"})
			messageKey = sent.GetMessageKey()
			return err
		}},
		{"attach envelope", func() error {
			_, err := resource.AttachEnvelope(ctx, &spacewave_chat_rpc.AttachEnvelopeRequest{
				MessageKey: messageKey, Envelope: &ChatEnvelope{Id: "$sent", Data: []byte(`{}`)},
			})
			return err
		}},
		{"read position", func() error {
			_, err := resource.UpdateReadPosition(ctx, &spacewave_chat_rpc.UpdateReadPositionRequest{NextIndex: next})
			return err
		}},
		{"moderators", func() error {
			_, err := resource.UpdateModerators(ctx, &spacewave_chat_rpc.UpdateModeratorsRequest{Add: []string{"alice"}})
			return err
		}},
	}
	for _, write := range writes {
		engine.refuse = true
		if err := write.run(); err != nil {
			t.Fatalf("superseded %s: %v", write.name, err)
		}
		if engine.refuse {
			t.Fatalf("%s was never superseded", write.name)
		}
		engine.refuse = true
		if err := write.run(); err != nil {
			t.Fatalf("repeated %s: %v", write.name, err)
		}
		if !engine.refuse {
			t.Fatalf("repeated %s committed an unchanged World", write.name)
		}
		engine.refuse = false
	}

	// Each change is stored once.
	message, err := world.LookupObjectBody[ChatMessage](ctx, ws, messageKey)
	if err != nil {
		t.Fatal(err)
	}
	after := channel()
	if after.GetMessageCount() != next || message.GetEnvelope().GetId() != "$sent" ||
		after.GetReadPositions()["alice"].GetNextIndex() != next || !after.HasModerator("alice") {
		t.Fatalf("channel %v, message %v", after, message)
	}
}
