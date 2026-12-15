//go:build !js

package spacewave_cli

import (
	"os"
	"strconv"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	s4wave_mount "github.com/s4wave/spacewave/sdk/mount"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// newSpaceCheckLegacyGrantsCommand builds the space check-legacy-grants
// subcommand.
func newSpaceCheckLegacyGrantsCommand(statePath *string, sessionIdx *uint) *cli.Command {
	return &cli.Command{
		Name:      "check-legacy-grants",
		Usage:     "find spaces whose key opens only through the blake3legacy fallback",
		ArgsUsage: "[space-id]...",
		Description: "Opens this session's key grant in every key epoch of each " +
			"space, or of every space in the session when none is named, and " +
			"reports the epochs whose grant opens only through the fallback for " +
			"keys written by GoScript v0.5.5 browser builds. It inspects the " +
			"local grants only and changes no key or membership of any space; " +
			"a space not yet mounted is mounted to read its state, which may " +
			"fetch and cache that state. An owner fixes a space whose current " +
			"epoch is legacy with space rotate-key.",
		Flags: []cli.Flag{outputFlag()},
		Action: func(c *cli.Context) error {
			ctx := c.Context
			return withDaemonSession(ctx, c, *statePath, *sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
				// Select the named Spaces, or every Space of the session.
				spaces, err := s4wave_mount.ListSpaces(ctx, sess)
				if err != nil {
					return err
				}
				names := make(map[string]string, len(spaces))
				var spaceIDs []string
				for _, sp := range spaces {
					id := sp.GetEntry().GetRef().GetProviderResourceRef().GetId()
					names[id] = sp.GetSpaceMeta().GetName()
					if c.NArg() == 0 {
						spaceIDs = append(spaceIDs, id)
					}
				}
				for _, arg := range c.Args().Slice() {
					id, err := client.resolveSpaceID(ctx, sess, arg)
					if err != nil {
						return err
					}
					spaceIDs = append(spaceIDs, id)
				}

				// Check each Space, keeping a failure as its result.
				results := make([]legacyGrantResult, 0, len(spaceIDs))
				for _, id := range spaceIDs {
					resp, err := sess.CheckSpaceLegacyGrants(ctx, id)
					results = append(results, legacyGrantResult{spaceID: id, name: names[id], resp: resp, err: err})
				}

				// Emit the results as JSON or YAML.
				if format := c.String("output"); format == "json" || format == "yaml" {
					data, err := marshalLegacyGrantResults(results)
					if err != nil {
						return err
					}
					return formatOutput(data, format)
				}

				// Print one row per Space.
				rows := [][]string{{"SPACE", "NAME", "OWNER", "EPOCH", "LEGACY EPOCHS", "STATUS"}}
				for _, res := range results {
					rows = append(rows, res.row())
				}
				writeTable(os.Stdout, "", rows)
				return nil
			})
		},
	}
}

// newSpaceRotateKeyCommand builds the space rotate-key subcommand.
func newSpaceRotateKeyCommand(statePath *string, sessionIdx *uint) *cli.Command {
	return &cli.Command{
		Name:      "rotate-key",
		Usage:     "issue a new space key to every member",
		ArgsUsage: "[space-id]",
		Description: "Issues the space's next key epoch, granting it to every " +
			"member who reads the space, with no change to who is a member. Only " +
			"an owner can rotate. Earlier epochs stay, so history stays readable. " +
			"Run it for a space space check-legacy-grants reports as legacy.",
		Action: func(c *cli.Context) error {
			// Mount the selected session.
			if c.NArg() > 1 {
				return errors.New("usage: space rotate-key [space-id]")
			}
			ctx := c.Context
			return withDaemonSession(ctx, c, *statePath, *sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
				// Resolve the Space and rotate its key.
				spaceID, err := client.resolveSpaceID(ctx, sess, c.Args().First())
				if err != nil {
					return err
				}
				resp, err := sess.RotateSpaceKey(ctx, spaceID)
				if err != nil {
					return err
				}

				// Report the new epoch and its readers.
				os.Stdout.WriteString("Rotated " + spaceID + " to key epoch " +
					strconv.FormatUint(resp.GetEpoch(), 10) + "; granted " +
					strings.Join(resp.GetGrantedPeerIds(), ", ") + "\n")
				return nil
			})
		},
	}
}

// legacyGrantResult is the legacy grant check of one Space.
type legacyGrantResult struct {
	// spaceID is the Space's shared object ID.
	spaceID string
	// name is the Space's display name, or empty.
	name string
	// resp is the check, or nil when err is set.
	resp *s4wave_session.CheckSpaceLegacyGrantsResponse
	// err is why the check failed, or nil.
	err error
}

// legacyEpochs returns the epochs whose grant opens only through the
// fallback, and whether the newest epoch is one of them.
func (r legacyGrantResult) legacyEpochs() ([]string, bool) {
	// Collect the legacy epochs and note the current one.
	var epochs []string
	var current bool
	for _, check := range r.resp.GetEpochs() {
		if !check.GetLegacy() {
			continue
		}
		epochs = append(epochs, strconv.FormatUint(check.GetEpoch(), 10))
		current = current || check.GetEpoch() == r.resp.GetCurrentEpoch()
	}
	return epochs, current
}

// status describes what the check found and what to do about it.
func (r legacyGrantResult) status() string {
	// Report a failed check and an unreadable grant first.
	if r.err != nil {
		return "error: " + r.err.Error()
	}

	// Require a held, readable grant in the current epoch before judging it.
	if len(r.resp.GetEpochs()) == 0 {
		return "no key epoch"
	}
	var head *s4wave_session.SpaceKeyEpochGrantCheck
	for _, check := range r.resp.GetEpochs() {
		if check.GetEpoch() == r.resp.GetCurrentEpoch() {
			head = check
		}
	}
	if !head.GetHeld() {
		return "missing grant: no key for the current epoch"
	}
	if head.GetError() != "" {
		return "unreadable: " + head.GetError()
	}

	// Name the fix for a legacy current epoch.
	epochs, current := r.legacyEpochs()
	switch {
	case current && r.resp.GetOwner():
		return "legacy: run space rotate-key"
	case current:
		return "legacy: ask an owner to run space rotate-key"
	case len(epochs) != 0:
		return "current; older epochs legacy"
	default:
		return "current"
	}
}

// row returns the table row of the result.
func (r legacyGrantResult) row() []string {
	// Fill the columns a failed check leaves empty.
	owner, epoch := "", ""
	if r.resp != nil {
		owner = strconv.FormatBool(r.resp.GetOwner())
		epoch = strconv.FormatUint(r.resp.GetCurrentEpoch(), 10)
	}
	epochs, _ := r.legacyEpochs()
	return []string{r.spaceID, r.name, owner, epoch, strings.Join(epochs, ","), r.status()}
}

// marshalLegacyGrantResults encodes results as a JSON array of objects with
// the Space, its status and the check, null when the check failed.
func marshalLegacyGrantResults(results []legacyGrantResult) ([]byte, error) {
	// Encode each Space's fields with its check.
	buf, ms := newMarshalBuf()
	ms.WriteArrayStart()
	var more bool
	for _, res := range results {
		ms.WriteMoreIf(&more)
		ms.WriteObjectStart()
		var f bool
		writeJSONStringField(ms, &f, "spaceId", res.spaceID)
		writeJSONStringField(ms, &f, "name", res.name)
		writeJSONStringField(ms, &f, "status", res.status())
		ms.WriteMoreIf(&f)
		ms.WriteObjectField("check")
		if res.resp != nil {
			res.resp.MarshalProtoJSON(ms)
		} else {
			ms.WriteNil()
		}
		ms.WriteObjectEnd()
	}
	ms.WriteArrayEnd()
	return buf.Bytes(), ms.Err()
}
