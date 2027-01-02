package spacewave_chat

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	spacewave_chat_rpc "github.com/s4wave/spacewave/sdk/chat/rpc"
	"github.com/sirupsen/logrus"
)

const (
	// maxChannelModerators bounds the moderator list one channel holds.
	maxChannelModerators = 256
	// maxModeratorIDLength bounds one moderator's person ID.
	maxModeratorIDLength = 1024
)

// ErrChatModeratorsForbidden is returned when someone other than a Space owner
// changes a channel's moderator list.
var ErrChatModeratorsForbidden = errors.New("only a space owner changes chat moderators")

// HasModerator reports whether the channel lists person as a moderator.
func (c *ChatChannel) HasModerator(person string) bool {
	_, found := slices.BinarySearch(c.GetModerators(), person)
	return person != "" && found
}

// AuthenticatedOperation selects the verified transaction signer on replay.
func (o *UpdateChatModeratorsOp) AuthenticatedOperation() {}

// Validate requires a channel and a bounded change that names each person once.
func (o *UpdateChatModeratorsOp) Validate() error {
	if o.GetObjectKey() == "" {
		return world.ErrEmptyObjectKey
	}
	return validateModeratorChange(o.GetAdd(), o.GetRemove())
}

// ApplyWorldOp changes the moderator list in replay order when a Space owner
// signed the operation.
func (o *UpdateChatModeratorsOp) ApplyWorldOp(ctx context.Context, _ *logrus.Entry, ws world.WorldState, sender peer.ID) (bool, error) {
	// Validate the change and require the authority that owns the Space.
	if err := o.Validate(); err != nil {
		return false, world.NewOpRefusedError(err)
	}
	if _, err := newReplayResource(ctx, o.GetObjectKey(), sender); err != nil {
		return false, err
	}
	if !world.OperationOwnerFromContext(ctx) {
		return false, world.NewOpRefusedError(ErrChatModeratorsForbidden)
	}

	// Rewrite the channel only when its list changes.
	channel, err := world.LookupObjectBody[ChatChannel](ctx, ws, o.GetObjectKey())
	if err != nil {
		err = refuseLookup(err)
		return !world.IsOpRefusedError(err), err
	}
	moderators, err := changeModerators(channel.GetModerators(), o.GetAdd(), o.GetRemove())
	if err != nil || slices.Equal(moderators, channel.GetModerators()) {
		return false, world.NewOpRefusedError(err)
	}
	channel.Moderators = moderators
	err = writeObjectBody(ctx, ws, o.GetObjectKey(), channel)
	return err != nil && !world.IsOpRefusedError(err), err
}

// validateModeratorChange requires a change naming each bounded person ID once.
func validateModeratorChange(add, remove []string) error {
	// A change names at least one person.
	if len(add) == 0 && len(remove) == 0 {
		return errors.New("chat moderator change names no person")
	}
	if len(add)+len(remove) > 2*maxChannelModerators {
		return errors.New("chat moderator change names too many people")
	}

	// Each person ID is bounded and appears once across both lists.
	seen := make(map[string]struct{}, len(add)+len(remove))
	for _, person := range slices.Concat(add, remove) {
		if person == "" || len(person) > maxModeratorIDLength {
			return errors.New("chat moderator requires a bounded person ID")
		}
		if _, dup := seen[person]; dup {
			return errors.Errorf("chat moderator change names %q twice", person)
		}
		seen[person] = struct{}{}
	}
	return nil
}

// changeModerators returns the sorted list after removing and adding people.
func changeModerators(moderators, add, remove []string) ([]string, error) {
	// Drop removed people, then add the new ones.
	removed := make(map[string]struct{}, len(remove))
	for _, person := range remove {
		removed[person] = struct{}{}
	}
	next := slices.DeleteFunc(slices.Clone(moderators), func(person string) bool {
		_, drop := removed[person]
		return drop
	})
	next = append(next, add...)

	// Keep the list sorted, without repeats, and bounded.
	slices.Sort(next)
	next = slices.Compact(next)
	if len(next) > maxChannelModerators {
		return nil, errors.Errorf("chat channel holds at most %d moderators", maxChannelModerators)
	}
	return next, nil
}

// UpdateModerators adds and removes channel moderators for a Space owner and
// returns the list afterward.
func (r *ChatResource) UpdateModerators(ctx context.Context, req *spacewave_chat_rpc.UpdateModeratorsRequest) (*spacewave_chat_rpc.UpdateModeratorsResponse, error) {
	// Bind the change to the World engine's accepted author.
	bound, err := r.operationResource(ctx)
	if err != nil {
		return nil, err
	}
	r = bound

	// Commit the change.
	moderators, changed, err := r.commitModerators(ctx, req)
	if err != nil {
		return nil, err
	}

	// Synchronize an accepted change before returning the list.
	if changed {
		if _, err := r.engine.Sync(ctx); err != nil {
			return nil, err
		}
	}
	return &spacewave_chat_rpc.UpdateModeratorsResponse{Moderators: moderators}, nil
}

// commitModerators applies the change as a replayable operation, which checks
// the owner's authority even when nothing changes, and commits only a change.
// It releases its transaction before the caller fences storage.
func (r *ChatResource) commitModerators(ctx context.Context, req *spacewave_chat_rpc.UpdateModeratorsRequest) ([]string, bool, error) {
	// Apply the change and note whether the list moved.
	var moderators []string
	var changed bool
	err := r.write(ctx, func(ctx context.Context, ws world.WorldState) (bool, error) {
		// Apply the change to the current list.
		prior, err := world.LookupObjectBody[ChatChannel](ctx, ws, r.objectKey)
		if err != nil {
			return false, err
		}
		before := slices.Clone(prior.GetModerators())
		op := &UpdateChatModeratorsOp{ObjectKey: r.objectKey, Add: req.GetAdd(), Remove: req.GetRemove()}
		if _, _, err := ws.ApplyWorldOp(ctx, op, r.device); err != nil {
			return false, err
		}

		// Commit only a list that changed.
		channel, err := world.LookupObjectBody[ChatChannel](ctx, ws, r.objectKey)
		if err != nil {
			return false, err
		}
		moderators = slices.Clone(channel.GetModerators())
		changed = !slices.Equal(moderators, before)
		return changed, nil
	})
	if err != nil {
		return nil, false, err
	}
	return moderators, changed, nil
}

var _ world.AuthenticatedOperation = (*UpdateChatModeratorsOp)(nil)
