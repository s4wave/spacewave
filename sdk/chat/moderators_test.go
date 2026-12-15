package spacewave_chat

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	db_world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/net/peer"
	chat_rpc "github.com/s4wave/spacewave/sdk/chat/rpc"
)

// TestUpdateModeratorsRPC checks that only a Space owner changes the list,
// that a change is idempotent, and that the list governs redaction.
func TestUpdateModeratorsRPC(t *testing.T) {
	// Start a World testbed for the channel.
	ctx := t.Context()
	tb, err := db_world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Create the channel the moderator list belongs to.
	ws := world.NewEngineWorldState(tb.Engine, true)
	const channelKey = "chat/channel/moderators"
	if _, _, err := ws.ApplyWorldOp(ctx, &CreateChatChannelOp{ObjectKey: channelKey, Name: "Moderators", Timestamp: timestamppb.Now()}, tb.Volume.GetPeerID()); err != nil {
		t.Fatal(err)
	}

	// Bind an owner, a writer and an author to the channel.
	owner := newChatResourceForRole(t, ws, tb.Engine, channelKey, "owner-device", "owner", true)
	t.Cleanup(owner.Close)
	carol := newChatResourceForPerson(t, ws, tb.Engine, channelKey, "carol-device", "carol")
	t.Cleanup(carol.Close)
	bob := newChatResourceForPerson(t, ws, tb.Engine, channelKey, "bob-device", "bob")
	t.Cleanup(bob.Close)

	// moderators reads the channel's list, and redact sends a redaction.
	moderators := func() []string {
		// Read the list through a writer's channel info.
		t.Helper()
		info, err := carol.GetChannelInfo(ctx, &chat_rpc.GetChannelInfoRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return info.GetModerators()
	}
	redact := func(r *ChatResource, target string) (*chat_rpc.SendMessageResponse, error) {
		return r.SendMessage(ctx, &chat_rpc.SendMessageRequest{Content: &ChatMessageContent{Content: &ChatMessageContent_Redaction{Redaction: &ChatRedaction{TargetKey: target}}}})
	}

	// A writer cannot change the list, even to add itself.
	if _, err := carol.UpdateModerators(ctx, &chat_rpc.UpdateModeratorsRequest{Add: []string{"carol"}}); !errors.Is(err, ErrChatModeratorsForbidden) {
		t.Fatalf("writer changed the moderator list: %v", err)
	}
	if got := moderators(); len(got) != 0 {
		t.Fatalf("refused change left moderators %v", got)
	}

	// Malformed changes are refused before they apply.
	for _, req := range []*chat_rpc.UpdateModeratorsRequest{
		{},
		{Add: []string{""}},
		{Add: []string{"carol"}, Remove: []string{"carol"}},
		{Add: []string{"carol", "carol"}},
	} {
		if _, err := owner.UpdateModerators(ctx, req); err == nil {
			t.Fatalf("accepted malformed change %v", req)
		}
	}

	// An unlisted owner cannot redact Bob's message.
	sent, err := bob.SendMessage(ctx, &chat_rpc.SendMessageRequest{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := redact(owner, sent.GetMessageKey()); !errors.Is(err, ErrChatRedactionForbidden) {
		t.Fatalf("unlisted owner redacted another person's message: %v", err)
	}

	// The owner lists Carol and itself in one sorted change, and a repeat
	// changes nothing.
	for range 2 {
		resp, err := owner.UpdateModerators(ctx, &chat_rpc.UpdateModeratorsRequest{Add: []string{"owner", "carol"}})
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"carol", "owner"}; !slices.Equal(resp.GetModerators(), want) || !slices.Equal(moderators(), want) {
			t.Fatalf("moderators %v, channel %v, want %v", resp.GetModerators(), moderators(), want)
		}
	}

	// A listed writer redacts Bob's message.
	redaction, err := redact(carol, sent.GetMessageKey())
	if err != nil {
		t.Fatal(err)
	}
	read, err := bob.GetMessage(ctx, &chat_rpc.GetMessageRequest{MessageKey: sent.GetMessageKey()})
	if err != nil || read.GetMessage().GetRedactedByKey() != redaction.GetMessageKey() {
		t.Fatalf("moderator redaction did not strip the body: %v %v", read, err)
	}

	// A removed moderator loses the right, while an author keeps their own.
	if _, err := owner.UpdateModerators(ctx, &chat_rpc.UpdateModeratorsRequest{Remove: []string{"carol", "absent"}}); err != nil {
		t.Fatal(err)
	}
	if got := moderators(); !slices.Equal(got, []string{"owner"}) {
		t.Fatalf("moderators after removal %v", got)
	}
	again, err := bob.SendMessage(ctx, &chat_rpc.SendMessageRequest{Text: "again"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := redact(carol, again.GetMessageKey()); !errors.Is(err, ErrChatRedactionForbidden) {
		t.Fatalf("removed moderator redacted another person's message: %v", err)
	}
	if _, err := redact(bob, again.GetMessageKey()); err != nil {
		t.Fatalf("author could not redact their own message: %v", err)
	}
}

// TestModeratorReplayOrder checks that replay judges each redaction against
// the moderator list held where the redaction applies, and that replaying the
// same order from the same base always builds the same World.
func TestModeratorReplayOrder(t *testing.T) {
	// Start from Bob's first entry in a channel on a block engine.
	c := newReorderChannel(t)
	target := c.keys["b0"]
	at := timestamppb.New(time.Unix(1_800_000_000, 0))

	// Each step is one operation signed by a person with a role.
	type step struct {
		person string
		owner  bool
		op     world.Operation
	}
	listCarol := step{"owner", true, &UpdateChatModeratorsOp{ObjectKey: GeneralChannelKey, Add: []string{"carol"}}}
	unlistCarol := step{"owner", true, &UpdateChatModeratorsOp{ObjectKey: GeneralChannelKey, Remove: []string{"carol"}}}
	carolListsHerself := step{"carol", false, &UpdateChatModeratorsOp{ObjectKey: GeneralChannelKey, Add: []string{"carol"}}}
	redactionReq := &chat_rpc.SendMessageRequest{TransactionId: "redact-b0", Content: &ChatMessageContent{Content: &ChatMessageContent_Redaction{Redaction: &ChatRedaction{TargetKey: target}}}}
	carolRedacts := step{"carol", false, &SendChatMessageOp{ObjectKey: GeneralChannelKey, Request: redactionReq, Timestamp: at}}

	// replay installs the base, applies the steps in order, and returns each
	// step's refusal and the resulting head.
	replay := func(steps ...step) ([]error, *bucket.ObjectRef) {
		t.Helper()
		c.install(c.base)
		errs := make([]error, len(steps))
		for i, s := range steps {
			ctx := world.WithOperationOwner(world.WithOperationPerson(c.ctx, s.person), s.owner)
			_, _, errs[i] = c.ws.ApplyWorldOp(ctx, s.op, peer.ID(s.person+"-device"))
		}
		return errs, c.eng.GetRootRef().Clone()
	}
	redactedBy := func() string {
		// Read which redaction stripped Bob's first message.
		t.Helper()
		message, err := world.LookupObjectBody[ChatMessage](c.ctx, c.ws, target)
		if err != nil {
			t.Fatal(err)
		}
		return message.GetRedactedByKey()
	}

	// Listed before the redaction: replay accepts it and strips the body.
	errs, listedHead := replay(listCarol, carolRedacts)
	if errs[0] != nil || errs[1] != nil || redactedBy() == "" {
		t.Fatalf("listed moderator's redaction: %v, redacted by %q", errs, redactedBy())
	}

	// Listed only after the redaction: replay refuses it.
	errs, _ = replay(carolRedacts, listCarol)
	if !errors.Is(errs[0], ErrChatRedactionForbidden) || errs[1] != nil || redactedBy() != "" {
		t.Fatalf("redaction before listing: %v, redacted by %q", errs, redactedBy())
	}

	// Removed before the redaction: replay refuses it.
	errs, _ = replay(listCarol, unlistCarol, carolRedacts)
	if !errors.Is(errs[2], ErrChatRedactionForbidden) || redactedBy() != "" {
		t.Fatalf("redaction after removal: %v, redacted by %q", errs, redactedBy())
	}

	// Listing herself grants Carol nothing.
	errs, _ = replay(carolListsHerself, carolRedacts)
	if !errors.Is(errs[0], ErrChatModeratorsForbidden) || !errors.Is(errs[1], ErrChatRedactionForbidden) || redactedBy() != "" {
		t.Fatalf("self-listed writer: %v, redacted by %q", errs, redactedBy())
	}

	// The same order replayed again builds the same head, after any other
	// order in between.
	if _, again := replay(listCarol, carolRedacts); !again.EqualVT(listedHead) {
		t.Fatal("replaying the same order built another head")
	}
}
