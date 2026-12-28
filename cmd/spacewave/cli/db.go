//go:build !js

package spacewave_cli

import (
	"context"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	"github.com/s4wave/spacewave/db/block"
	sql_mysql "github.com/s4wave/spacewave/db/sql/mysql"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_sql_world "github.com/s4wave/spacewave/sdk/sql/world"
)

// newDbCommand builds the top-level db command group for SQL database objects.
func newDbCommand(_ func() cli_entrypoint.CliBus) *cli.Command {
	return &cli.Command{
		Name:  "db",
		Usage: "manage SQL database objects",
		Subcommands: []*cli.Command{
			buildDbCreateCommand(),
			buildDbListCommand(),
		},
	}
}

// createSqlDbObject creates a new empty SQL database World object at key in
// engine.
func createSqlDbObject(ctx context.Context, engine world.Engine, key string) error {
	// Validate the object key before opening a write transaction.
	if key == "" {
		return errors.New("object key required")
	}
	if findSubpathDelimiter(key) >= 0 {
		return errors.New("object key cannot contain /-/")
	}

	// Open a write transaction on the World engine.
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		return errors.Wrap(err, "new transaction")
	}
	defer tx.Discard()

	// Create the SQL database object with an empty MySQL root block.
	created, _, err := world.CreateWorldObject(ctx, tx, key, func(bcs *block.Cursor) error {
		bcs.SetBlock(sql_mysql.NewRootBlock(), true)
		return nil
	})
	world.ReleaseObjectState(created)
	if err != nil {
		return errors.Wrap(err, "create SQL database object")
	}

	// Assign the SQL database object type and commit the transaction.
	if err := world_types.SetObjectType(ctx, tx, key, s4wave_sql_world.SqlDbTypeID); err != nil {
		return errors.Wrap(err, "set SQL database object type")
	}
	if err := tx.Commit(ctx); err != nil {
		return errors.Wrap(err, "commit transaction")
	}
	return nil
}

// listSqlDbObjects returns all SQL database objects in engine sorted by key.
func listSqlDbObjects(ctx context.Context, engine world.Engine) ([]typedObjectEntry, error) {
	// Open a read transaction on the World engine.
	tx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, errors.Wrap(err, "new transaction")
	}
	defer tx.Discard()

	// List all objects typed as SQL databases and sort them by key.
	keys, err := world_types.ListObjectsWithType(ctx, tx, s4wave_sql_world.SqlDbTypeID)
	if err != nil {
		return nil, errors.Wrap(err, "list SQL database objects")
	}
	slices.Sort(keys)
	entries := make([]typedObjectEntry, 0, len(keys))
	for _, key := range keys {
		entries = append(entries, typedObjectEntry{
			key:    key,
			typeID: s4wave_sql_world.SqlDbTypeID,
		})
	}
	return entries, nil
}

// buildDbCreateCommand builds the db create subcommand.
func buildDbCreateCommand() *cli.Command {
	var statePath, spaceID string
	var sessIdx int
	return &cli.Command{
		Name:      "create",
		Usage:     "create a SQL database object in the Space",
		ArgsUsage: "[<object-key>]",
		Flags:     commonFsFlags(&statePath, &spaceID, &sessIdx),
		Action: func(c *cli.Context) error {
			// Take the requested object key or generate a unique key when omitted.
			key := strings.TrimSpace(c.Args().First())
			if key == "" {
				key = "db/" + strings.ToLower(ulid.NewULID())
			}
			if findSubpathDelimiter(key) >= 0 {
				return errors.New("object key cannot contain /-/")
			}

			// Mount the Space World engine for the selected session.
			sessionIdx, err := sessionIndexOr(sessIdx, 1)
			if err != nil {
				return err
			}
			engine, cleanup, _, err := mountSpaceWorldEngine(c.Context, c, statePath, uint(sessionIdx), spaceID)
			if err != nil {
				return err
			}
			defer cleanup()

			// Create the SQL database object and print its key.
			if err := createSqlDbObject(c.Context, engine, key); err != nil {
				return err
			}
			_, err = io.WriteString(os.Stdout, key+"\n")
			return err
		},
	}
}

// buildDbListCommand builds the db list subcommand.
func buildDbListCommand() *cli.Command {
	var statePath, spaceID string
	var sessIdx int
	return &cli.Command{
		Name:  "list",
		Usage: "list SQL database objects in the Space",
		Flags: append(commonFsFlags(&statePath, &spaceID, &sessIdx),
			outputFlag(),
			&cli.BoolFlag{
				Name:  "json",
				Usage: "output as JSON",
			},
		),
		Action: func(c *cli.Context) error {
			// Mount the Space World engine for the selected session.
			sessionIdx, err := sessionIndexOr(sessIdx, 1)
			if err != nil {
				return err
			}
			engine, cleanup, _, err := mountSpaceWorldEngine(c.Context, c, statePath, uint(sessionIdx), spaceID)
			if err != nil {
				return err
			}
			defer cleanup()

			// List all SQL database objects and write them in the requested format.
			entries, err := listSqlDbObjects(c.Context, engine)
			if err != nil {
				return err
			}
			return writeTypedObjectList(os.Stdout, entries, "no SQL databases", resolveListOutputFormat(c))
		},
	}
}
