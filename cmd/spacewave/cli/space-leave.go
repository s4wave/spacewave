//go:build !js

package spacewave_cli

import (
	"os"
	"slices"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// newSpaceLeaveCommand builds the space leave subcommand.
func newSpaceLeaveCommand(statePath *string, sessionIdx *uint) *cli.Command {
	var successor string
	return &cli.Command{
		Name:      "leave",
		Usage:     "leave a space, keeping its local data",
		ArgsUsage: "[space-id]",
		Description: "Removes this session from the space; the data it holds " +
			"stays on this device. When this session owns the space and others " +
			"remain, ownership passes to --successor, a member named by verified " +
			"account ID, name or peer ID. Unproven account claims must be named " +
			"by peer ID. Without it the remaining member with the highest role, " +
			"earliest admitted, becomes the owner.",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "successor",
				Usage:       "member who becomes the owner: verified account ID, name or peer ID",
				Destination: &successor,
			},
		},
		Action: func(c *cli.Context) error {
			// Mount the selected session.
			if c.NArg() > 1 {
				return errors.New("usage: space leave [space-id] [--successor <member>]")
			}
			ctx := c.Context
			return withDaemonSession(ctx, c, *statePath, *sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
				// Resolve the Space, and the successor's peer from its members.
				spaceID, err := client.resolveSpaceID(ctx, sess, c.Args().First())
				if err != nil {
					return err
				}
				var successorPeer string
				if successor != "" {
					state, err := watchSpaceMembers(ctx, client, sess, spaceID)
					if err != nil {
						return err
					}
					successorPeer, err = successorPeerID(state, successor)
					if err != nil {
						return err
					}
				}

				// Leave, handing ownership to the successor when this session owns the Space.
				if _, err := sess.LeaveSpace(ctx, spaceID, successorPeer); err != nil {
					return errors.Wrap(err, "leave space")
				}
				if successorPeer != "" {
					os.Stdout.WriteString("Left " + spaceID + "; successor " + successorPeer + "\n")
				} else {
					os.Stdout.WriteString("Left " + spaceID + "\n")
				}
				return nil
			})
		},
	}
}

// successorPeerID returns the participant peer that name selects as the
// owner's successor. A peer ID selects itself. A verified account ID or name
// selects that member's peer with the highest role, the earliest in
// configuration order among equals, as the default successor is chosen. An
// unproven account claim or an account that more than one storage peer claims
// is refused, so the caller must name a peer ID instead. The viewer cannot
// succeed itself.
func successorPeerID(state *s4wave_space.SpaceSharingState, name string) (string, error) {
	// Find the first member the name selects, as space members remove does.
	members := state.GetParticipantInfo()
	idx := slices.IndexFunc(members, func(member *s4wave_space.SpaceParticipantInfo) bool {
		return name == member.GetAccountId() ||
			name == member.GetEntityId() ||
			slices.Contains(member.GetPeerIds(), name)
	})
	if idx < 0 {
		return "", errors.Errorf("%s is not a member of this space", name)
	}
	member := members[idx]
	if member.GetIsSelf() {
		return "", errors.Errorf("%s is you; name another member", name)
	}
	if slices.Contains(member.GetPeerIds(), name) {
		return name, nil
	}
	if member.GetAccountDisputed() {
		return "", errors.Errorf("more than one member claims account %s; name a peer instead", name)
	}

	// Pick the member's strongest peer and refuse an unproven account claim.
	peers := make(map[string]struct{}, len(member.GetPeerIds()))
	for _, id := range member.GetPeerIds() {
		peers[id] = struct{}{}
	}
	var best *sobject.SOParticipantConfig
	for _, p := range state.GetParticipants() {
		if _, ok := peers[p.GetPeerId()]; !ok {
			continue
		}
		if best == nil || p.GetRole() > best.GetRole() {
			best = p
		}
	}
	if best == nil {
		return "", errors.Errorf("%s has no participant peer in this space", name)
	}
	if best.GetEntityId() == "" {
		return "", errors.Errorf(
			"account %s is claimed without proof; name a peer ID instead (peers: %s)",
			name,
			strings.Join(member.GetPeerIds(), ", "),
		)
	}
	return best.GetPeerId(), nil
}
