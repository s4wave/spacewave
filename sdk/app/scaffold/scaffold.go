// Package scaffold generates starter app.ts and view.tsx files for a new
// two-file Space app folder that builds and installs unchanged.
package scaffold

import (
	"bytes"
	"context"
	"strings"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
)

// StarterFiles returns the two starter files (app.ts and view.tsx) for a new
// Space app with the given id and display title.
func StarterFiles(appID, title string) map[string][]byte {
	// Normalize defaults so callers always receive valid, buildable starter files.
	if strings.TrimSpace(appID) == "" {
		appID = "starter/items"
	}
	if strings.TrimSpace(title) == "" {
		title = "Shared items"
	}
	objectKey := strings.ReplaceAll(strings.TrimSpace(appID), "/", "-")

	// Build app.ts and view.tsx using only carried imports and @s4wave/ui kit primitives.
	appTS := "import { defineApp, z } from 'spacewave/app'\n\n" +
		"export default defineApp({\n" +
		"  id: " + jsString(appID) + ",\n" +
		"  version: 1,\n" +
		"  title: " + jsString(title) + ",\n" +
		"  description: 'A shared two-file Space app.',\n" +
		"  icon: 'list',\n" +
		"  collections: {\n" +
		"    items: z.object({\n" +
		"      text: z.string().min(1),\n" +
		"      done: z.boolean(),\n" +
		"    }),\n" +
		"  },\n" +
		"})\n" +
		"  .mutation('add', z.object({ id: z.string().min(1), text: z.string().min(1) }), async ({ items }, { id, text }) => {\n" +
		"    await items.put(id, { text, done: false })\n" +
		"  })\n" +
		"  .mutation('toggle', z.object({ id: z.string().min(1) }), async ({ items }, { id }) => {\n" +
		"    await items.update(id, (item) => ({ ...item, done: !item.done }))\n" +
		"  })\n" +
		"  .create(" + jsString(objectKey) + ")\n"

	// Build view.tsx using only carried imports and @s4wave/ui kit primitives.
	viewTSX := "import { useState } from 'react'\n" +
		"import { defineView, useMutation, useRows } from 'spacewave/view'\n" +
		"import { Button, EmptyState, Input, Page, Stack } from '@s4wave/ui'\n" +
		"import app from './app'\n\n" +
		"export default defineView(app, function StarterView() {\n" +
		"  const [draft, setDraft] = useState('')\n" +
		"  const rows = useRows(app, 'items')\n" +
		"  const add = useMutation(app, 'add')\n" +
		"  const toggle = useMutation(app, 'toggle')\n\n" +
		"  const submit = () => {\n" +
		"    const text = draft.trim()\n" +
		"    if (!text) return\n" +
		"    setDraft('')\n" +
		"    void add({ id: crypto.randomUUID(), text })\n" +
		"  }\n\n" +
		"  return (\n" +
		"    <Page title={" + jsString(title) + "} lead=\"Changes sync live with everyone in this Space.\">\n" +
		"      <Stack direction=\"horizontal\" gap=\"sm\">\n" +
		"        <Input value={draft} onChange={(e) => setDraft(e.target.value)} placeholder=\"Add an item\" />\n" +
		"        <Button disabled={!draft.trim() || add.pending} onClick={submit}>Add</Button>\n" +
		"      </Stack>\n" +
		"      {rows.map(({ key, value }) => (\n" +
		"        <Button key={key} pressed={value.done} disabled={toggle.pending} onClick={() => void toggle({ id: key })}>\n" +
		"          {value.done ? '✓ ' : ''}{value.text}\n" +
		"        </Button>\n" +
		"      ))}\n" +
		"      {rows.length === 0 && <EmptyState title=\"No items yet.\" />}\n" +
		"    </Page>\n" +
		"  )\n" +
		"})\n"

	return map[string][]byte{
		"app.ts":   []byte(appTS),
		"view.tsx": []byte(viewTSX),
	}
}

// jsString returns s as a JavaScript string literal. A Go quoted string is not
// one: JavaScript rejects escapes such as \a and \U0001f600.
func jsString(s string) string {
	var a fastjson.Arena
	return string(a.NewString(s).MarshalTo(nil))
}

// WriteStarterFolder creates a Space UnixFS folder at folderKey containing the
// two starter files app.ts and view.tsx.
func WriteStarterFolder(ctx context.Context, ws world.WorldState, sender peer.ID, folderKey, appID, title string) error {
	// Initialize the folder object in the Space World.
	if _, _, err := unixfs_world.FsInit(ctx, ws, sender, folderKey, unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Now()); err != nil {
		return errors.Wrap(err, "init starter folder")
	}

	// Write each starter file into the folder object.
	for name, data := range StarterFiles(appID, title) {
		obj, err := world.MustGetObject(ctx, ws, folderKey)
		if err != nil {
			return err
		}
		_, _, err = unixfs_world.FsMknodWithContent(ctx, ws, obj, sender, unixfs_world.FSType_FSType_FS_NODE,
			[]string{name}, unixfs.NewFSCursorNodeType_File(), int64(len(data)), bytes.NewReader(data), 0o644, time.Now())
		world.ReleaseObjectState(obj)
		if err != nil {
			return errors.Wrapf(err, "write starter file %s", name)
		}
	}
	return nil
}
