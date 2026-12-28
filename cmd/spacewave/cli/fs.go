//go:build !js

package spacewave_cli

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/util/ulid"
	"github.com/ghodss/yaml"
	"github.com/pkg/errors"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	s4wave_unixfs "github.com/s4wave/spacewave/sdk/unixfs"
	sdk_engine "github.com/s4wave/spacewave/sdk/world/engine"
	"golang.org/x/term"
)

// streamFile writes length bytes of the file behind svc from offset to w
// through one ReadStream call. A length <= 0 writes to the end of the file.
func streamFile(
	ctx context.Context,
	svc s4wave_unixfs.SRPCFSHandleResourceServiceClient,
	offset, length int64,
	w io.Writer,
) error {
	strm, err := svc.ReadStream(ctx, &s4wave_unixfs.HandleReadStreamRequest{
		Offset: offset,
		Length: length,
	})
	if err != nil {
		return errors.Wrap(err, "read file")
	}
	defer strm.Close()
	for {
		frame, err := strm.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errors.Wrap(err, "read file")
		}
		if _, err := w.Write(frame.GetData()); err != nil {
			return errors.Wrap(err, "write output")
		}
	}
}

const (
	// uploadTreeFrameSize is the payload of one UploadTree data frame, matching
	// the maximum frame size accepted by FSHandleResource.UploadTree.
	uploadTreeFrameSize = 64 * 1024
	// stdinUploadTreeProbeBytes is the size threshold below which stdin is
	// buffered to determine its exact length and committed via UploadTree.
	stdinUploadTreeProbeBytes = 1024 * 1024
	// writeChunkSize is the chunk size for the streaming WriteAt fallback used
	// only when stdin exceeds stdinUploadTreeProbeBytes.
	writeChunkSize = 2 * 1024 * 1024
	// progressMinBytes is the minimum file size that renders an inline stderr
	// progress bar on a terminal.
	progressMinBytes = 256 * 1024
)

// newFsCommand builds the fs command group for filesystem operations.
func newFsCommand(_ func() cli_entrypoint.CliBus) *cli.Command {
	return &cli.Command{
		Name:  "fs",
		Usage: "filesystem operations on UnixFS objects",
		Subcommands: []*cli.Command{
			buildFsCreateCommand(),
			buildFsListCommand(),
			newFsSyncCommand(),
			newFsLinkCommand(),
			newFsResetRootCommand(),
			newFsRestoreCommand(),
			buildFsLsCommand(),
			buildFsCatCommand(),
			buildFsMkdirCommand(),
			buildFsRmCommand(),
			buildFsWriteCommand(),
			buildFsMvCommand(),
			buildFsStatCommand(),
			buildFsNcduCommand(),
		},
	}
}

// typedObjectEntry holds one World object's key and object type ID for list
// output.
type typedObjectEntry struct {
	// key is the World object key.
	key string
	// typeID is the World ObjectType identifier.
	typeID string
}

// unixfsObjectTypeIDs lists the World ObjectType IDs recognized as UnixFS
// objects by fs list.
var unixfsObjectTypeIDs = []string{
	unixfs_world.FSNodeTypeID,
	unixfs_world.FSObjectTypeID,
	unixfs_world.FSHostVolumeTypeID,
}

// createFsObject creates a new empty UnixFS root object at key in engine.
func createFsObject(ctx context.Context, engine world.Engine, key string) error {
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

	// Initialize the empty UnixFS root object and commit the transaction.
	op := unixfs_world.NewFsInitOp(
		key,
		unixfs_world.FSType_FSType_FS_NODE,
		nil,
		false,
		time.Now(),
	)
	if _, _, err := tx.ApplyWorldOp(ctx, op, ""); err != nil {
		return errors.Wrap(err, "create UnixFS object")
	}
	if err := tx.Commit(ctx); err != nil {
		return errors.Wrap(err, "commit transaction")
	}
	return nil
}

// listFsObjects returns all UnixFS objects in engine sorted by key.
func listFsObjects(ctx context.Context, engine world.Engine) ([]typedObjectEntry, error) {
	// Open a read transaction on the World engine.
	tx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, errors.Wrap(err, "new transaction")
	}
	defer tx.Discard()

	// Collect objects for each recognized UnixFS ObjectType.
	var entries []typedObjectEntry
	for _, typeID := range unixfsObjectTypeIDs {
		keys, err := world_types.ListObjectsWithType(ctx, tx, typeID)
		if err != nil {
			return nil, errors.Wrap(err, "list UnixFS objects")
		}
		for _, key := range keys {
			entries = append(entries, typedObjectEntry{
				key:    key,
				typeID: typeID,
			})
		}
	}

	// Sort entries by key for deterministic output.
	slices.SortFunc(entries, func(a, b typedObjectEntry) int {
		if c := cmp.Compare(a.key, b.key); c != 0 {
			return c
		}
		return cmp.Compare(a.typeID, b.typeID)
	})
	return entries, nil
}

// writeTypedObjectList writes typed World object entries to w in text, JSON, or
// YAML format.
func writeTypedObjectList(w io.Writer, entries []typedObjectEntry, emptyMsg, outputFormat string) error {
	// Emit JSON or YAML when a structured output format was requested.
	if outputFormat == "json" || outputFormat == "yaml" {
		buf, ms := newMarshalBuf()
		ms.WriteArrayStart()
		var af bool
		for _, entry := range entries {
			ms.WriteMoreIf(&af)
			ms.WriteObjectStart()
			var f bool
			writeJSONStringField(ms, &f, "key", entry.key)
			writeJSONStringField(ms, &f, "type", entry.typeID)
			ms.WriteObjectEnd()
		}
		ms.WriteArrayEnd()
		if outputFormat == "yaml" {
			yamlData, err := yaml.JSONToYAML(buf.Bytes())
			if err != nil {
				return errors.Wrap(err, "convert json to yaml")
			}
			_, err = w.Write(yamlData)
			return err
		}
		_, err := w.Write(append(buf.Bytes(), '\n'))
		return err
	}

	// Reject unknown output formats.
	if outputFormat != "" && outputFormat != "text" && outputFormat != "table" {
		return errors.Errorf("unsupported output format: %s", outputFormat)
	}

	// Report when no objects match, otherwise write an aligned table.
	if len(entries) == 0 {
		_, err := io.WriteString(w, emptyMsg+"\n")
		return err
	}
	rows := make([][]string, 0, len(entries)+1)
	rows = append(rows, []string{"KEY", "TYPE"})
	for _, entry := range entries {
		rows = append(rows, []string{entry.key, entry.typeID})
	}
	writeTable(w, "", rows)
	return nil
}

// resolveListOutputFormat resolves the effective output format from --output
// and the --json convenience flag.
func resolveListOutputFormat(c *cli.Context) string {
	if c.Bool("json") {
		return "json"
	}
	return c.String("output")
}

// buildFsCreateCommand builds the fs create subcommand.
func buildFsCreateCommand() *cli.Command {
	var statePath, spaceID string
	var sessIdx int
	return &cli.Command{
		Name:      "create",
		Usage:     "create a UnixFS object in the Space",
		ArgsUsage: "[<object-key>]",
		Flags:     commonFsFlags(&statePath, &spaceID, &sessIdx),
		Action: func(c *cli.Context) error {
			// Take the requested object key or generate a unique key when omitted.
			key := strings.TrimSpace(c.Args().First())
			if key == "" {
				key = "fs/" + strings.ToLower(ulid.NewULID())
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

			// Create the UnixFS object and print its key.
			if err := createFsObject(c.Context, engine, key); err != nil {
				return err
			}
			_, err = io.WriteString(os.Stdout, key+"\n")
			return err
		},
	}
}

// buildFsListCommand builds the fs list subcommand.
func buildFsListCommand() *cli.Command {
	var statePath, spaceID string
	var sessIdx int
	return &cli.Command{
		Name:  "list",
		Usage: "list UnixFS objects in the Space",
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

			// List all UnixFS objects and write them in the requested format.
			entries, err := listFsObjects(c.Context, engine)
			if err != nil {
				return err
			}
			return writeTypedObjectList(os.Stdout, entries, "no UnixFS objects", resolveListOutputFormat(c))
		},
	}
}

// fsURIGrammar is the shared URI argument documentation included in each fs
// subcommand's --help description. Newlines are preserved in cli help output
// (each line is reindented under DESCRIPTION:).
const fsURIGrammar = `Each URI argument selects the session, space, object, and (optionally) a
path inside the object. Three forms are accepted:

  object key only          my-object
  object key + path        my-object/-/some/dir
  full URI                 /u/1/so/my-space/-/my-object/-/some/dir

The "/-/" sequence delimits URI segments. The first segment is the object
key (the entity within a space). Later segments form the UnixFS path inside
that object. In the full form, "/u/{n}" selects the session by index and
"so/{space-id}" selects the space. Percent escapes are decoded after the
URI is split, so a key holding "%" writes it as "%25", and a "-" segment or a
leading, trailing or doubled slash is written "%2D" or "%2F"; a part that is
not valid percent-encoding is read as written. A path copied from the
browser address bar reads the same here, except that the web UI decodes
before it splits, so it reads "%2D", "%2E" and "%2F" as structure.

When the short forms are used the session index defaults to 1 and the space
is resolved from the daemon's default space. The --space and --session-index
flags (or SPACEWAVE_SPACE / SPACEWAVE_SESSION_INDEX) override the values
parsed from each URI.`

// fsURIDescription composes a help description from a lead sentence, the
// shared URI grammar, and a subcommand-specific examples block.
func fsURIDescription(lead, examples string) string {
	return lead + "\n\n" + fsURIGrammar + "\n\nEXAMPLES:\n\n" + examples
}

// fsURI holds the parsed components needed for FS operations.
type fsURI struct {
	sessionIdx uint32
	spaceID    string
	objectKey  string
	path       string
}

// parseFsURI parses a URI argument and optional flags into fsURI components.
// If spaceFlag is non-empty, it overrides the space from the URI.
// If sessFlag is non-zero, it overrides the session from the URI.
func parseFsURI(arg string, spaceFlag string, sessFlag int) (fsURI, error) {
	// Require a URI argument.
	if arg == "" {
		return fsURI{}, errors.New("URI argument required")
	}

	// Parse the Spacewave URI.
	parsed, err := s4wave_space.ParseSpacewaveURI(arg)
	if err != nil {
		return fsURI{}, errors.Wrap(err, "parse URI")
	}

	// Take the session and Space from the URI unless flags override them.
	sessIdx, err := sessionIndexOr(sessFlag, parsed.SessionIdx)
	if err != nil {
		return fsURI{}, err
	}
	result := fsURI{
		sessionIdx: sessIdx,
		spaceID:    parsed.SpaceID,
	}
	if spaceFlag != "" {
		result.spaceID = spaceFlag
	}

	// segments: [0]=objectKey, [1]=path within object, [2+]=nested
	if len(parsed.Segments) > 0 {
		result.objectKey = parsed.Segments[0]
	}
	if len(parsed.Segments) > 1 {
		result.path = parsed.Segments[1]
	}

	// Require an object key in the URI.
	if result.objectKey == "" {
		return fsURI{}, errors.New("object key required in URI")
	}

	return result, nil
}

// fsContext holds the mounted resources for FS operations.
type fsContext struct {
	fsSvc s4wave_unixfs.SRPCFSHandleResourceServiceClient
	// resClient is the resource client for creating sub-references.
	resClient *resource_client.Client
}

// mountFsContext connects to the daemon and mounts the full chain to get
// an FSHandleResourceService client for the given URI.
func mountFsContext(c *cli.Context, statePath string, uri fsURI) (*fsContext, func(), error) {
	// Mount the existing UnixFS object without creating it.
	return mountFsContextWithResolver(c, statePath, uri, nil)
}

// mountFsContextCreate mounts the UnixFS object at uri, creating an empty
// UnixFS directory object at uri.objectKey first when none exists.
func mountFsContextCreate(c *cli.Context, statePath string, uri fsURI) (*fsContext, func(), error) {
	// Ensure the root UnixFS object exists before mounting its handle.
	return mountFsContextWithResolver(c, statePath, uri, func(ctx context.Context, engine *sdk_engine.SDKEngine) (string, error) {
		if _, err := ensureGitLfsObject(ctx, engine, uri.objectKey); err != nil {
			return "", err
		}
		return uri.objectKey, nil
	})
}

func mountFsContextWithResolver(
	c *cli.Context,
	statePath string,
	uri fsURI,
	resolveObjectKey func(ctx context.Context, engine *sdk_engine.SDKEngine) (string, error),
) (*fsContext, func(), error) {
	// Mount the object chain and wrap its UnixFS handle client.
	mount, err := mountObjectChain(c, statePath, uri, resolveObjectKey)
	if err != nil {
		return nil, nil, err
	}
	fsSvc := s4wave_unixfs.NewSRPCFSHandleResourceServiceClient(mount.TypedClient)
	return &fsContext{
		fsSvc:     fsSvc,
		resClient: mount.client.resClient,
	}, mount.release, nil
}

// lookupPath navigates from the root FSHandle to the given path.
// Returns the SRPC client for the handle at that path and a cleanup function.
// If fsPath is empty, returns the root handle's service directly.
func (fc *fsContext) lookupPath(c *cli.Context, fsPath string) (s4wave_unixfs.SRPCFSHandleResourceServiceClient, func(), error) {
	// Return the root handle when the path is empty.
	if fsPath == "" {
		return fc.fsSvc, func() {}, nil
	}

	// Look up the path from the root handle.
	ctx := c.Context
	resp, err := fc.fsSvc.LookupPath(ctx, &s4wave_unixfs.HandleLookupPathRequest{Path: fsPath})
	if err != nil {
		return nil, nil, errors.Wrap(err, "lookup path "+fsPath)
	}

	// Open the child handle from the lookup resource.
	ref := fc.resClient.CreateResourceReference(resp.GetResourceId())
	childClient, err := ref.GetClient()
	if err != nil {
		ref.Release()
		return nil, nil, errors.Wrap(err, "child handle client")
	}

	// Wrap the child handle and release its reference on cleanup.
	childSvc := s4wave_unixfs.NewSRPCFSHandleResourceServiceClient(childClient)
	cleanup := func() {
		ref.Release()
	}
	return childSvc, cleanup, nil
}

// lookupParentAndName navigates to the parent directory of fsPath and returns
// the parent's FSHandle service, the base name, and a cleanup function.
// If fsPath has no parent (e.g., it is a top-level name), the root handle is used.
func (fc *fsContext) lookupParentAndName(c *cli.Context, fsPath string) (s4wave_unixfs.SRPCFSHandleResourceServiceClient, string, func(), error) {
	// Split the path into its parent directory and base name.
	dir := path.Dir(fsPath)
	base := path.Base(fsPath)
	if dir == "." || dir == "/" {
		dir = ""
	}

	// Look up the parent directory.
	svc, cleanup, err := fc.lookupPath(c, dir)
	if err != nil {
		return nil, "", nil, err
	}
	return svc, base, cleanup, nil
}

// commonFsFlags returns the flags shared by all fs subcommands.
func commonFsFlags(statePath *string, spaceID *string, sessIdx *int) []cli.Flag {
	return []cli.Flag{
		statePathFlag(statePath),
		socketPathFlag(),
		&cli.StringFlag{
			Name:        "space",
			Usage:       "space ID (overrides URI)",
			EnvVars:     []string{"SPACEWAVE_SPACE"},
			Destination: spaceID,
		},
		&cli.IntFlag{
			Name:        "session-index",
			Usage:       "session index (overrides URI)",
			EnvVars:     []string{"SPACEWAVE_SESSION_INDEX"},
			Destination: sessIdx,
		},
	}
}

// buildFsLsCommand builds the fs ls subcommand.
func buildFsLsCommand() *cli.Command {
	var statePath, spaceID string
	var sessIdx int
	return &cli.Command{
		Name:      "ls",
		Usage:     "list directory contents",
		ArgsUsage: "<uri>",
		Description: fsURIDescription(
			"List entries in a directory inside a UnixFS object.",
			`  # list the root of an object in the default space and session
  spacewave fs ls my-object

  # list a subdirectory inside an object
  spacewave fs ls my-object/-/docs/images

  # list using the full URI form (session 1, space "my-space")
  spacewave fs ls /u/1/so/my-space/-/my-object/-/docs

  # override the space and session via flags
  spacewave fs ls --space my-space --session-index 2 my-object/-/docs`,
		),
		Flags: commonFsFlags(&statePath, &spaceID, &sessIdx),
		Action: func(c *cli.Context) error {
			// Parse the directory URI.
			uri, err := parseFsURI(c.Args().First(), spaceID, sessIdx)
			if err != nil {
				return err
			}

			// Mount or create the UnixFS object and release it when the command returns.
			fc, cleanup, err := mountFsContextCreate(c, statePath, uri)
			if err != nil {
				return err
			}
			defer cleanup()

			// Look up the directory path.
			svc, pathCleanup, err := fc.lookupPath(c, uri.path)
			if err != nil {
				return err
			}
			defer pathCleanup()

			// Open a directory listing stream.
			ctx := c.Context
			strm, err := svc.Readdir(ctx, &s4wave_unixfs.HandleReaddirRequest{})
			if err != nil {
				return errors.Wrap(err, "readdir")
			}

			// Define the directory entry record.
			type entryInfo struct {
				Name    string
				Size    uint64
				IsDir   bool
				Mode    uint32
				ModTime int64
			}

			// Read directory entries until the stream is done.
			var entries []entryInfo
			for {
				resp, err := strm.Recv()
				if err != nil {
					return errors.Wrap(err, "recv readdir")
				}
				if resp.GetDone() {
					break
				}
				entry := resp.GetEntry()
				if entry == nil {
					continue
				}
				entries = append(entries, entryInfo{
					Name:    entry.GetName(),
					Size:    entry.GetSize(),
					IsDir:   entry.GetIsDir(),
					Mode:    entry.GetMode(),
					ModTime: entry.GetModTime(),
				})
			}

			// Emit the entries as JSON or YAML when that output format was requested.
			outputFormat := c.String("output")
			if outputFormat == "json" || outputFormat == "yaml" {
				buf, ms := newMarshalBuf()
				ms.WriteArrayStart()
				var af bool
				for _, e := range entries {
					ms.WriteMoreIf(&af)
					ms.WriteObjectStart()
					var f bool
					ms.WriteMoreIf(&f)
					ms.WriteObjectField("name")
					ms.WriteString(e.Name)
					ms.WriteMoreIf(&f)
					ms.WriteObjectField("size")
					ms.WriteUint64(e.Size)
					ms.WriteMoreIf(&f)
					ms.WriteObjectField("isDir")
					ms.WriteBool(e.IsDir)
					ms.WriteMoreIf(&f)
					ms.WriteObjectField("mode")
					ms.WriteUint32(e.Mode)
					if e.ModTime != 0 {
						ms.WriteMoreIf(&f)
						ms.WriteObjectField("modTime")
						ms.WriteInt64(e.ModTime)
					}
					ms.WriteObjectEnd()
				}
				ms.WriteArrayEnd()
				return formatOutput(buf.Bytes(), outputFormat)
			}

			// Write each entry as a type, mode, size, and name line.
			w := os.Stdout
			for _, e := range entries {
				modeStr := os.FileMode(e.Mode).String()
				sizeStr := strconv.FormatUint(e.Size, 10)
				// pad the size to 10 chars
				for len(sizeStr) < 10 {
					sizeStr = " " + sizeStr
				}
				typeChar := "-"
				if e.IsDir {
					typeChar = "d"
				}
				w.WriteString(typeChar + " " + modeStr + " " + sizeStr + " " + e.Name + "\n")
			}

			return nil
		},
	}
}

// buildFsCatCommand builds the fs cat subcommand.
func buildFsCatCommand() *cli.Command {
	var statePath, spaceID string
	var sessIdx int
	var offset, limit uint64
	return &cli.Command{
		Name:      "cat",
		Usage:     "read file contents to stdout",
		ArgsUsage: "<uri>",
		Description: fsURIDescription(
			"Read the contents of a file inside a UnixFS object to stdout.",
			`  # print a whole file
  spacewave fs cat my-object/-/notes.txt

  # print a 1KiB window starting at byte 4096
  spacewave fs cat --offset 4096 --limit 1024 my-object/-/big.bin

  # full URI form
  spacewave fs cat /u/1/so/my-space/-/my-object/-/notes.txt`,
		),
		Flags: append(commonFsFlags(&statePath, &spaceID, &sessIdx),
			&cli.Uint64Flag{
				Name:        "offset",
				Usage:       "byte offset to start reading from",
				EnvVars:     []string{"SPACEWAVE_OFFSET"},
				Value:       0,
				Destination: &offset,
			},
			&cli.Uint64Flag{
				Name:        "limit",
				Usage:       "maximum bytes to read (0 = read all)",
				EnvVars:     []string{"SPACEWAVE_LIMIT"},
				Value:       0,
				Destination: &limit,
			},
		),
		Action: func(c *cli.Context) error {
			// Reject an offset or limit that does not fit in int64, then parse the URI.
			if offset > math.MaxInt64 || limit > math.MaxInt64 {
				return errors.New("offset and limit must fit in int64")
			}
			uri, err := parseFsURI(c.Args().First(), spaceID, sessIdx)
			if err != nil {
				return err
			}

			// Mount or create the UnixFS object and release it when the command returns.
			fc, cleanup, err := mountFsContextCreate(c, statePath, uri)
			if err != nil {
				return err
			}
			defer cleanup()

			// Look up the file path.
			svc, pathCleanup, err := fc.lookupPath(c, uri.path)
			if err != nil {
				return err
			}
			defer pathCleanup()

			//nolint:gosec // the MaxInt64 check above bounds offset and limit.
			return streamFile(c.Context, svc, int64(offset), int64(limit), os.Stdout)
		},
	}
}

// buildFsMkdirCommand builds the fs mkdir subcommand.
func buildFsMkdirCommand() *cli.Command {
	var statePath, spaceID string
	var sessIdx int
	return &cli.Command{
		Name:      "mkdir",
		Usage:     "create a directory (and parents)",
		ArgsUsage: "<uri>",
		Description: fsURIDescription(
			"Create a directory inside a UnixFS object, including any missing parents.",
			`  # create a/b/c under the object root
  spacewave fs mkdir my-object/-/a/b/c

  # full URI form
  spacewave fs mkdir /u/1/so/my-space/-/my-object/-/a/b/c`,
		),
		Flags: commonFsFlags(&statePath, &spaceID, &sessIdx),
		Action: func(c *cli.Context) error {
			// Parse the directory URI.
			uri, err := parseFsURI(c.Args().First(), spaceID, sessIdx)
			if err != nil {
				return err
			}

			// Require a path for mkdir.
			if uri.path == "" {
				return errors.New("path required for mkdir")
			}

			// Mount or create the UnixFS object and release it when the command returns.
			fc, cleanup, err := mountFsContextCreate(c, statePath, uri)
			if err != nil {
				return err
			}
			defer cleanup()

			// Create the directory and any missing parents.
			ctx := c.Context
			parts := strings.Split(uri.path, "/")
			_, err = fc.fsSvc.MkdirAll(ctx, &s4wave_unixfs.HandleMkdirAllRequest{
				PathParts: parts,
				Mode:      0o755,
			})
			if err != nil {
				return errors.Wrap(err, "mkdir")
			}

			return nil
		},
	}
}

// buildFsRmCommand builds the fs rm subcommand.
func buildFsRmCommand() *cli.Command {
	var statePath, spaceID string
	var sessIdx int
	return &cli.Command{
		Name:      "rm",
		Usage:     "remove a file or directory",
		ArgsUsage: "<uri>",
		Description: fsURIDescription(
			"Remove a file or directory inside a UnixFS object. The URI must include a path; removing an object root is not supported.",
			`  # delete a file
  spacewave fs rm my-object/-/old/notes.txt

  # delete a directory
  spacewave fs rm my-object/-/old`,
		),
		Flags: commonFsFlags(&statePath, &spaceID, &sessIdx),
		Action: func(c *cli.Context) error {
			// Parse the path URI.
			uri, err := parseFsURI(c.Args().First(), spaceID, sessIdx)
			if err != nil {
				return err
			}

			// Require a path for rm.
			if uri.path == "" {
				return errors.New("path required for rm")
			}

			// Mount or create the UnixFS object and release it when the command returns.
			fc, cleanup, err := mountFsContextCreate(c, statePath, uri)
			if err != nil {
				return err
			}
			defer cleanup()

			// Look up the parent directory and entry name.
			parentSvc, name, parentCleanup, err := fc.lookupParentAndName(c, uri.path)
			if err != nil {
				return err
			}
			defer parentCleanup()

			// Remove the entry from its parent.
			ctx := c.Context
			_, err = parentSvc.Remove(ctx, &s4wave_unixfs.HandleRemoveRequest{
				Names: []string{name},
			})
			if err != nil {
				return errors.Wrap(err, "remove")
			}

			return nil
		},
	}
}

// resolveFsWriteTarget interprets positional local-file shorthands for
// spacewave fs write / put:
//   - "put <local-file> <uri>" sets --from=<local-file> and writes to <uri>
//   - "put <local-file>" (when <local-file> is an existing regular file with no
//     "/-/" delimiter) sets --from=<local-file> and writes to "files/-/<name>"
func resolveFsWriteTarget(args []string, fromPath string) (string, string) {
	// Keep explicit --from or empty args unchanged.
	if fromPath != "" || len(args) == 0 {
		if len(args) == 0 {
			return "", fromPath
		}
		return args[0], fromPath
	}

	// Two positional args treat the first as a local file and the second as URI.
	if len(args) >= 2 {
		return args[1], args[0]
	}

	// One arg without "/-/" that points to an existing local file uploads into files/-/<basename>.
	arg := args[0]
	if !strings.Contains(arg, "/-/") {
		if info, err := os.Stat(arg); err == nil && !info.IsDir() {
			return "files/-/" + filepath.Base(arg), arg
		}
	}
	return arg, ""
}

// buildFsWriteCommand builds the fs write subcommand.
func buildFsWriteCommand() *cli.Command {
	var statePath, spaceID, fromPath string
	var sessIdx int
	return &cli.Command{
		Name:      "write",
		Aliases:   []string{"put"},
		Usage:     "write data to a file from stdin or local file",
		ArgsUsage: "<uri>",
		Description: fsURIDescription(
			"Write data to a file inside a UnixFS object, creating it if needed. "+
				"The target file is truncated before writing. Input comes from stdin unless --from is given.",
			`  # write a file from stdin
  echo hello | spacewave fs write my-object/-/greeting.txt

  # upload a local file
  spacewave fs write --from ./report.pdf my-object/-/docs/report.pdf

  # full URI form
  spacewave fs write --from ./report.pdf /u/1/so/my-space/-/my-object/-/docs/report.pdf`,
		),
		Flags: append(commonFsFlags(&statePath, &spaceID, &sessIdx),
			&cli.StringFlag{
				Name:        "from",
				Usage:       "local file path to read from (default: stdin)",
				EnvVars:     []string{"SPACEWAVE_FROM"},
				Destination: &fromPath,
			},
		),
		Action: func(c *cli.Context) error {
			// Resolve positional local-file shorthand and parse the target URI.
			uriArg, resolvedFrom := resolveFsWriteTarget(c.Args().Slice(), fromPath)
			fromPath = resolvedFrom
			uri, err := parseFsURI(uriArg, spaceID, sessIdx)
			if err != nil {
				return err
			}
			if uri.path == "" {
				return errors.New("path required for write")
			}

			// Mount or create the UnixFS object before writing the file.
			fc, cleanup, err := mountFsContextCreate(c, statePath, uri)
			if err != nil {
				return err
			}
			defer cleanup()

			// Stream regular local files directly through single-commit UploadTree.
			ctx := c.Context
			if fromPath != "" {
				f, err := os.Open(fromPath)
				if err != nil {
					return errors.Wrap(err, "open local file")
				}
				defer f.Close()
				if info, statErr := f.Stat(); statErr == nil && info.Mode().IsRegular() {
					return uploadFileViaTree(ctx, fc.fsSvc, uri.path, f, info.Size())
				}
				return writeViaWriteAt(ctx, c, fc, uri.path, f, -1)
			}

			// Probe stdin up to stdinUploadTreeProbeBytes so bounded inputs also use UploadTree.
			probe := make([]byte, stdinUploadTreeProbeBytes)
			n, readErr := io.ReadFull(os.Stdin, probe)
			if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
				return uploadFileViaTree(ctx, fc.fsSvc, uri.path, bytes.NewReader(probe[:n]), int64(n))
			}
			if readErr != nil {
				return errors.Wrap(readErr, "read stdin")
			}

			// Fall back to chunked WriteAt for unbounded streaming stdin larger than the probe.
			return writeViaWriteAt(ctx, c, fc, uri.path, io.MultiReader(bytes.NewReader(probe[:n]), os.Stdin), -1)
		},
	}
}

// uploadFileViaTree streams totalBytes from reader into fsPath through one
// UploadTree call, staging blobs outside the object's write lock and landing
// the file and any missing parent directories in a single durable commit.
func uploadFileViaTree(
	ctx context.Context,
	rootSvc s4wave_unixfs.SRPCFSHandleResourceServiceClient,
	fsPath string,
	reader io.Reader,
	totalBytes int64,
) error {
	// Open the UploadTree stream and send the overwriting FileStart header.
	strm, err := rootSvc.UploadTree(ctx)
	if err != nil {
		return errors.Wrap(err, "open upload stream")
	}
	defer strm.Close()
	if err := sendUploadTreeFrame(strm, &s4wave_unixfs.HandleUploadTreeRequest{
		Body: &s4wave_unixfs.HandleUploadTreeRequest_FileStart{
			FileStart: &s4wave_unixfs.HandleUploadTreeFileStart{
				Path:      fsPath,
				TotalSize: totalBytes,
				Mode:      0o644,
				Expect:    &s4wave_unixfs.HandleUploadTreeFileStart_Overwrite{Overwrite: true},
			},
		},
	}); err != nil {
		return errors.Wrap(err, "start upload")
	}

	// Stream the file payload in 64 KiB frames with live terminal progress.
	showProgress := term.IsTerminal(int(os.Stderr.Fd())) && totalBytes > progressMinBytes
	start := time.Now()
	lastReport := time.Time{}
	buf := make([]byte, uploadTreeFrameSize)
	var written int64
	for remaining := totalBytes; remaining > 0; {
		n := int(min(remaining, uploadTreeFrameSize))
		if _, err := io.ReadFull(reader, buf[:n]); err != nil {
			if showProgress {
				os.Stderr.WriteString("\n")
			}
			return errors.Wrap(err, "read input")
		}
		if err := sendUploadTreeFrame(strm, &s4wave_unixfs.HandleUploadTreeRequest{
			Body: &s4wave_unixfs.HandleUploadTreeRequest_Data{Data: buf[:n]},
		}); err != nil {
			if showProgress {
				os.Stderr.WriteString("\n")
			}
			return errors.Wrap(err, "upload data")
		}
		written += int64(n)
		remaining -= int64(n)
		if showProgress && (lastReport.IsZero() || time.Since(lastReport) >= 250*time.Millisecond) {
			printWriteProgress(fsPath, written, totalBytes, time.Since(start), "")
			lastReport = time.Now()
		}
	}

	// Commit the uploaded file and report completion on the terminal.
	if showProgress {
		printWriteProgress(fsPath, written, totalBytes, time.Since(start), " — committing...")
	}
	resp, err := strm.CloseAndRecv()
	if err != nil {
		if showProgress {
			os.Stderr.WriteString("\n")
		}
		return errors.Wrap(err, "commit upload")
	}
	res := resp.GetWritten()
	if res.GetFilesWritten() != 1 || res.GetBytesWritten() != totalBytes {
		if showProgress {
			os.Stderr.WriteString("\n")
		}
		return errors.Errorf(
			"upload wrote %d files and %d bytes, want 1 file and %d bytes",
			res.GetFilesWritten(),
			res.GetBytesWritten(),
			totalBytes,
		)
	}
	if showProgress {
		printWriteProgress(fsPath, written, totalBytes, time.Since(start), " — done")
		os.Stderr.WriteString("\n")
	}
	return nil
}

// sendUploadTreeFrame sends one frame on strm and retrieves the server's real
// error from CloseAndRecv when the stream has already been closed by the daemon.
func sendUploadTreeFrame(
	strm s4wave_unixfs.SRPCFSHandleResourceService_UploadTreeClient,
	msg *s4wave_unixfs.HandleUploadTreeRequest,
) error {
	// Return immediately when the frame sends cleanly.
	err := strm.Send(msg)
	if err == nil {
		return nil
	}

	// Prefer the daemon's stream verdict over the transport's send refusal.
	if _, verdict := strm.CloseAndRecv(); verdict != nil {
		return verdict
	}
	return err
}

// writeViaWriteAt writes an unknown-length stream using chunked WriteAt calls.
func writeViaWriteAt(
	ctx context.Context,
	c *cli.Context,
	fc *fsContext,
	fsPath string,
	reader io.Reader,
	totalBytes int64,
) error {
	// Look up or create the target file handle before truncating and writing.
	svc, pathCleanup, err := fc.lookupPath(c, fsPath)
	if err != nil {
		parentSvc, baseName, parentCleanup, parentErr := fc.lookupParentAndName(c, fsPath)
		if parentErr != nil {
			return errors.Wrap(err, "lookup path "+fsPath)
		}
		_, mknodErr := parentSvc.Mknod(ctx, &s4wave_unixfs.HandleMknodRequest{
			Names: []string{baseName},
			Mode:  0o644,
		})
		parentCleanup()
		if mknodErr != nil {
			return errors.Wrap(mknodErr, "create file "+baseName)
		}
		svc, pathCleanup, err = fc.lookupPath(c, fsPath)
		if err != nil {
			return errors.Wrap(err, "lookup after create "+fsPath)
		}
	}
	defer pathCleanup()

	// Truncate the target file, stream chunks, and commit the buffered tail.
	if _, err := svc.Truncate(ctx, &s4wave_unixfs.HandleTruncateRequest{Size: 0}); err != nil {
		return errors.Wrap(err, "truncate before write")
	}
	if err := writeFileChunks(ctx, svc, reader, fsPath, totalBytes); err != nil {
		return err
	}
	if _, err := svc.Sync(ctx, &s4wave_unixfs.HandleSyncRequest{}); err != nil {
		return errors.Wrap(err, "sync")
	}
	return nil
}

// writeFileChunks streams reader to svc via WriteAt in writeChunkSize chunks
// and prints inline progress to stderr when stderr is a terminal.
func writeFileChunks(
	ctx context.Context,
	svc s4wave_unixfs.SRPCFSHandleResourceServiceClient,
	reader io.Reader,
	displayPath string,
	totalBytes int64,
) error {
	// Prepare the chunk buffer and terminal progress state.
	buf := make([]byte, writeChunkSize)
	showProgress := term.IsTerminal(int(os.Stderr.Fd())) && (totalBytes < 0 || totalBytes > writeChunkSize)
	start := time.Now()
	lastReport := time.Time{}
	var pos int64

	// Read full chunks until EOF and write each chunk at the current offset.
	for {
		n, readErr := io.ReadFull(reader, buf)
		if n > 0 {
			if _, err := svc.WriteAt(ctx, &s4wave_unixfs.HandleWriteAtRequest{
				Offset: pos,
				Data:   buf[:n],
			}); err != nil {
				if showProgress {
					os.Stderr.WriteString("\n")
				}
				return errors.Wrap(err, "write at offset "+strconv.FormatInt(pos, 10))
			}
			pos += int64(n)
			if showProgress && (lastReport.IsZero() || time.Since(lastReport) >= 250*time.Millisecond) {
				printWriteProgress(displayPath, pos, totalBytes, time.Since(start), "")
				lastReport = time.Now()
			}
		}
		if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
			break
		}
		if readErr != nil {
			if showProgress {
				os.Stderr.WriteString("\n")
			}
			return errors.Wrap(readErr, "read input")
		}
	}

	// Print final progress line when progress output was active.
	if showProgress {
		printWriteProgress(displayPath, pos, totalBytes, time.Since(start), " — done")
		os.Stderr.WriteString("\n")
	}
	return nil
}

// printWriteProgress writes a single carriage-return progress line to stderr.
func printWriteProgress(name string, written, total int64, elapsed time.Duration, suffix string) {
	// Compute throughput in MiB/s and format with or without percentage.
	mib := float64(written) / (1024 * 1024)
	rate := 0.0
	if secs := elapsed.Seconds(); secs > 0 {
		rate = mib / secs
	}
	if total > 0 {
		totalMiB := float64(total) / (1024 * 1024)
		pct := min(100.0, 100.0*float64(written)/float64(total))
		_, _ = fmt.Fprintf(os.Stderr, "\r\x1b[2KWriting %s: %.1f / %.1f MiB (%.0f%%, %.1f MiB/s)%s", name, mib, totalMiB, pct, rate, suffix)
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "\r\x1b[2KWriting %s: %.1f MiB (%.1f MiB/s)%s", name, mib, rate, suffix)
}

// buildFsMvCommand builds the fs mv subcommand.
func buildFsMvCommand() *cli.Command {
	var statePath, spaceID string
	var sessIdx int
	return &cli.Command{
		Name:      "mv",
		Usage:     "rename/move a file or directory",
		ArgsUsage: "<source-uri> <dest-uri>",
		Description: fsURIDescription(
			"Rename or move a file or directory inside a UnixFS object. The source and destination URIs "+
				"must point at the same space and the same object; only the path within the object may differ.",
			`  # rename a file in place
  spacewave fs mv my-object/-/old.txt my-object/-/new.txt

  # move a file into a different directory
  spacewave fs mv my-object/-/inbox/note.md my-object/-/archive/2026/note.md`,
		),
		Flags: commonFsFlags(&statePath, &spaceID, &sessIdx),
		Action: func(c *cli.Context) error {
			// Require source and destination URIs.
			if c.NArg() < 2 {
				return errors.New("source and destination URIs required")
			}

			// Parse the source and destination URIs.
			srcURI, err := parseFsURI(c.Args().Get(0), spaceID, sessIdx)
			if err != nil {
				return errors.Wrap(err, "parse source URI")
			}
			dstURI, err := parseFsURI(c.Args().Get(1), spaceID, sessIdx)
			if err != nil {
				return errors.Wrap(err, "parse dest URI")
			}

			// Require both paths to be in the same Space and object.
			if srcURI.objectKey != dstURI.objectKey {
				return errors.New("source and destination must be in the same object")
			}
			if srcURI.spaceID != dstURI.spaceID {
				return errors.New("source and destination must be in the same space")
			}
			if srcURI.path == "" {
				return errors.New("source path required for mv")
			}
			if dstURI.path == "" {
				return errors.New("destination path required for mv")
			}

			// Mount the source UnixFS object and release it when the command returns.
			fc, cleanup, err := mountFsContext(c, statePath, srcURI)
			if err != nil {
				return err
			}
			defer cleanup()

			// look up the source: navigate to the parent directory
			// and get the entry handle
			srcSvc, _, srcCleanup, err := fc.lookupParentAndName(c, srcURI.path)
			if err != nil {
				return errors.Wrap(err, "lookup source parent")
			}
			defer srcCleanup()

			// Take the source entry name.
			srcName := path.Base(srcURI.path)

			// look up the source entry to get a handle on it
			ctx := c.Context
			srcEntryResp, err := srcSvc.Lookup(ctx, &s4wave_unixfs.HandleLookupRequest{Name: srcName})
			if err != nil {
				return errors.Wrap(err, "lookup source entry")
			}

			// Open the source entry handle and release its reference when the command returns.
			srcEntryRef := fc.resClient.CreateResourceReference(srcEntryResp.GetResourceId())
			srcEntryClient, err := srcEntryRef.GetClient()
			if err != nil {
				srcEntryRef.Release()
				return errors.Wrap(err, "source entry client")
			}
			srcEntrySvc := s4wave_unixfs.NewSRPCFSHandleResourceServiceClient(srcEntryClient)
			defer srcEntryRef.Release()

			// look up the destination parent directory
			dstParentSvc, _, dstCleanup, err := fc.lookupParentAndName(c, dstURI.path)
			if err != nil {
				return errors.Wrap(err, "lookup dest parent")
			}
			defer dstCleanup()

			// clone the dest parent to get a resource ID for it
			dstParentCloneResp, err := dstParentSvc.Clone(ctx, &s4wave_unixfs.HandleCloneRequest{})
			if err != nil {
				return errors.Wrap(err, "clone dest parent")
			}
			dstParentResourceID := dstParentCloneResp.GetResourceId()
			dstParentCloneRef := fc.resClient.CreateResourceReference(dstParentResourceID)
			defer dstParentCloneRef.Release()

			// Take the destination entry name.
			dstName := path.Base(dstURI.path)

			// Rename the source entry into the destination parent.
			_, err = srcEntrySvc.Rename(ctx, &s4wave_unixfs.HandleRenameRequest{
				DestParentResourceId: dstParentResourceID,
				DestName:             dstName,
			})
			if err != nil {
				return errors.Wrap(err, "rename")
			}

			return nil
		},
	}
}

// buildFsStatCommand builds the fs stat subcommand.
func buildFsStatCommand() *cli.Command {
	var statePath, spaceID string
	var sessIdx int
	return &cli.Command{
		Name:      "stat",
		Usage:     "show file or directory information",
		ArgsUsage: "<uri>",
		Description: fsURIDescription(
			"Show metadata (name, type, size, mode, modification time) for a file or directory inside a UnixFS object. Omit the path to stat the object's UnixFS root.",
			`  # stat the root of an object
  spacewave fs stat my-object

  # stat a file
  spacewave fs stat my-object/-/docs/report.pdf

  # full URI form
  spacewave fs stat /u/1/so/my-space/-/my-object/-/docs/report.pdf`,
		),
		Flags: commonFsFlags(&statePath, &spaceID, &sessIdx),
		Action: func(c *cli.Context) error {
			// Parse the path URI.
			uri, err := parseFsURI(c.Args().First(), spaceID, sessIdx)
			if err != nil {
				return err
			}

			// Mount or create the UnixFS object and release it when the command returns.
			fc, cleanup, err := mountFsContextCreate(c, statePath, uri)
			if err != nil {
				return err
			}
			defer cleanup()

			// Look up the path.
			svc, pathCleanup, err := fc.lookupPath(c, uri.path)
			if err != nil {
				return err
			}
			defer pathCleanup()

			// Read the file info.
			ctx := c.Context
			resp, err := svc.GetFileInfo(ctx, &s4wave_unixfs.HandleGetFileInfoRequest{})
			if err != nil {
				return errors.Wrap(err, "get file info")
			}

			// Require a file info record.
			info := resp.GetInfo()
			if info == nil {
				return errors.New("no file info returned")
			}

			// Copy the name, size, mode, modification time, and directory flag.
			name := info.GetName()
			size := info.GetSize()
			mode := info.GetMode()
			modTime := info.GetModTime()
			isDir := info.GetIsDir()

			// Emit the file info as JSON or YAML when that output format was requested.
			outputFormat := c.String("output")
			if outputFormat == "json" || outputFormat == "yaml" {
				buf, ms := newMarshalBuf()
				ms.WriteObjectStart()
				var f bool
				ms.WriteMoreIf(&f)
				ms.WriteObjectField("name")
				ms.WriteString(name)
				ms.WriteMoreIf(&f)
				ms.WriteObjectField("size")
				ms.WriteInt64(size)
				ms.WriteMoreIf(&f)
				ms.WriteObjectField("mode")
				ms.WriteUint32(mode)
				if modTime != 0 {
					ms.WriteMoreIf(&f)
					ms.WriteObjectField("modTime")
					ms.WriteInt64(modTime)
				}
				ms.WriteMoreIf(&f)
				ms.WriteObjectField("isDir")
				ms.WriteBool(isDir)
				ms.WriteObjectEnd()
				return formatOutput(buf.Bytes(), outputFormat)
			}

			// Write the name, type, size, mode, and modification time.
			w := os.Stdout
			displayName := name
			if displayName == "" {
				displayName = uri.path
				if displayName == "" {
					displayName = "(root)"
				}
			}
			typeStr := "file"
			if isDir {
				typeStr = "directory"
			}
			fields := [][2]string{
				{"Name", displayName},
				{"Type", typeStr},
				{"Size", strconv.FormatInt(size, 10)},
				{"Mode", os.FileMode(mode).String()},
			}
			if modTime > 0 {
				t := time.Unix(modTime, 0)
				fields = append(fields, [2]string{"Modified", t.Format(time.RFC3339)})
			}
			writeFields(w, fields)

			return nil
		},
	}
}
