//go:build !js

package spacewave_cli

import (
	"bytes"
	"context"
	"io"
	"strings"

	"github.com/pkg/errors"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	sdk_engine "github.com/s4wave/spacewave/sdk/world/engine"
)

// listObjectsPageSize is the number of objects requested per ListObjects page.
const listObjectsPageSize = 500

// objectLister reads one page of World object metadata, as SDKTx does.
type objectLister interface {
	// ListObjects returns at most limit entries under prefix after startAfter.
	ListObjects(ctx context.Context, prefix, delimiter, startAfter string, limit uint32) (objects []*world_types.ObjectMetadata, prefixes []string, more bool, err error)
}

// objectRootRef returns the BlockRef, in B58, that the root of the object at
// key names, or "" when the object has no root block.
type objectRootRef func(ctx context.Context, key string) (string, error)

// txRootRef reads each object's root ref from tx, the transaction the listing
// reads, with one GetObject and one GetRootRef call per object.
func txRootRef(tx world.WorldState) objectRootRef {
	return func(ctx context.Context, key string) (string, error) {
		// Look up the object the listing just returned.
		obj, found, err := tx.GetObject(ctx, key)
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return "", errors.Wrapf(err, "get object %q", key)
		}
		if !found {
			return "", errors.Errorf("listed object %q is missing from the same transaction", key)
		}

		// Read its root ref.
		ref, _, err := obj.GetRootRef(ctx)
		if err != nil {
			return "", errors.Wrapf(err, "root ref of object %q", key)
		}
		if root := ref.GetRootRef(); !root.GetEmpty() {
			return root.MarshalString(), nil
		}
		return "", nil
	}
}

// withObjectLister runs fn with a World transaction of engine, which it
// discards afterwards. The transaction lists the objects and reads their
// state.
func withObjectLister(ctx context.Context, engine *sdk_engine.SDKEngine, fn func(*sdk_engine.SDKTx) error) error {
	// Read every page from one World transaction.
	tx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		return errors.Wrap(err, "new transaction")
	}
	defer tx.Discard()
	sdkTx, ok := tx.(*sdk_engine.SDKTx)
	if !ok {
		return errors.Errorf("unexpected world transaction type %T", tx)
	}
	return fn(sdkTx)
}

// eachObjectPage calls fn with each bounded page of objects under prefix in key
// order, holding one page at a time. It stops at the first error.
func eachObjectPage(ctx context.Context, lister objectLister, prefix string, fn func([]*world_types.ObjectMetadata) error) error {
	var startAfter string
	for {
		// Read the next page.
		objects, _, more, err := lister.ListObjects(ctx, prefix, "", startAfter, listObjectsPageSize)
		if err != nil {
			return errors.Wrap(err, "list objects")
		}

		// Hand it over, then continue after its last key.
		if err := fn(objects); err != nil {
			return err
		}
		if !more || len(objects) == 0 {
			return nil
		}
		startAfter = objects[len(objects)-1].ObjectKey
	}
}

// splitObjectPage separates the type registrations from the objects of one
// page, as the Space state reports them.
func splitObjectPage(page []*world_types.ObjectMetadata) ([]*space_world.WorldContentsObject, []*space_world.WorldContentsObjectType) {
	// Route each entry by its key prefix.
	var objs []*space_world.WorldContentsObject
	var types []*space_world.WorldContentsObjectType
	for _, obj := range page {
		if typeID, ok := strings.CutPrefix(obj.ObjectKey, world_types.TypesPrefix); ok {
			types = append(types, &space_world.WorldContentsObjectType{ObjectType: typeID})
			continue
		}
		objs = append(objs, &space_world.WorldContentsObject{
			ObjectKey:       obj.ObjectKey,
			ParentObjectKey: obj.ParentObjectKey,
			ObjectType:      obj.TypeID,
		})
	}
	return objs, types
}

// collectWorldContents reads every object under prefix into one listing, for
// callers that need the whole set.
func collectWorldContents(ctx context.Context, lister objectLister, prefix string) (*space_world.WorldContents, error) {
	wc := &space_world.WorldContents{}
	err := eachObjectPage(ctx, lister, prefix, func(page []*world_types.ObjectMetadata) error {
		objs, types := splitObjectPage(page)
		wc.Objects = append(wc.Objects, objs...)
		wc.ObjectTypes = append(wc.ObjectTypes, types...)
		return nil
	})
	return wc, err
}

// listWorldContents reads the objects under prefix one bounded page at a time,
// so a large Space never needs one oversized response, and returns them all.
// Object type registrations are listed as types.
func listWorldContents(ctx context.Context, engine *sdk_engine.SDKEngine, prefix string) (wc *space_world.WorldContents, err error) {
	err = withObjectLister(ctx, engine, func(tx *sdk_engine.SDKTx) error {
		wc, err = collectWorldContents(ctx, tx, prefix)
		return err
	})
	return wc, err
}

// streamWorldContents prints the objects under prefix as each page arrives,
// holding one page of objects, so the first rows appear before the walk ends.
// Text output is a key and type table aligned per page, with one header. JSON
// output is the one WorldContents document, whose arrays grow as pages arrive.
// A failure leaves the rows already written, and a JSON document unfinished.
// YAML sorts the document's keys, so it is collected and written once. With
// rootRefs the table adds each object's root ref, read in the same
// transaction.
func streamWorldContents(ctx context.Context, w io.Writer, engine *sdk_engine.SDKEngine, prefix, outputFormat string, rootRefs bool) error {
	return withObjectLister(ctx, engine, func(tx *sdk_engine.SDKTx) error {
		var roots objectRootRef
		if rootRefs {
			roots = txRootRef(tx)
		}
		return streamObjects(ctx, w, tx, prefix, outputFormat, roots)
	})
}

// streamObjects writes the objects l lists under prefix in outputFormat. A
// non-nil roots adds the ROOT REF column, which only the table has.
func streamObjects(ctx context.Context, w io.Writer, l objectLister, prefix, outputFormat string, roots objectRootRef) error {
	// Refuse the root column in the formats that have no place for it.
	if roots != nil && (outputFormat == "json" || outputFormat == "yaml") {
		return errors.New("--root-refs prints only the table output")
	}

	// Write the format.
	switch outputFormat {
	case "json":
		return streamWorldContentsJSON(ctx, w, l, prefix)
	case "yaml":
		wc, err := collectWorldContents(ctx, l, prefix)
		if err != nil {
			return err
		}
		data, err := wc.MarshalJSON()
		if err != nil {
			return err
		}
		return formatOutput(data, outputFormat)
	}
	return streamWorldContentsTable(ctx, w, l, prefix, roots)
}

// streamWorldContentsTable writes each page's objects as table rows, with the
// header before the first row, and "no objects" when there are none. A
// non-nil roots fills a third column with each object's root ref.
func streamWorldContentsTable(ctx context.Context, w io.Writer, l objectLister, prefix string, roots objectRootRef) error {
	// Write each page's rows as the page arrives.
	wrote := false
	err := eachObjectPage(ctx, l, prefix, func(page []*world_types.ObjectMetadata) error {
		// Skip a page of only type registrations.
		objs, _ := splitObjectPage(page)
		if len(objs) == 0 {
			return nil
		}

		// Write the page's rows in one write, after the header on the first.
		var rows [][]string
		if !wrote {
			rows = append(rows, []string{"KEY", "TYPE"})
			if roots != nil {
				rows[0] = append(rows[0], "ROOT REF")
			}
		}
		for _, obj := range objs {
			row := []string{obj.GetObjectKey(), obj.GetObjectType()}
			if roots != nil {
				ref, err := roots(ctx, obj.GetObjectKey())
				if err != nil {
					return err
				}
				row = append(row, ref)
			}
			rows = append(rows, row)
		}
		var buf bytes.Buffer
		writeTable(&buf, "", rows)
		wrote = true
		_, err := w.Write(buf.Bytes())
		return err
	})

	// Say so when no page held an object.
	if err != nil || wrote {
		return err
	}
	_, err = io.WriteString(w, "no objects\n")
	return err
}

// streamWorldContentsJSON writes the WorldContents document as one line. Each
// page's objects join the "objects" array as they arrive, and the type
// registrations, few and ordered after the objects, close the document.
func streamWorldContentsJSON(ctx context.Context, w io.Writer, l objectLister, prefix string) error {
	// Write each page's objects into the open array.
	objects := 0
	var types []*space_world.WorldContentsObjectType
	err := eachObjectPage(ctx, l, prefix, func(page []*world_types.ObjectMetadata) error {
		// Keep the types for the end, and skip a page with no objects.
		objs, pageTypes := splitObjectPage(page)
		types = append(types, pageTypes...)
		if len(objs) == 0 {
			return nil
		}

		// Write the page's objects in one write, opening the array first.
		var buf bytes.Buffer
		for _, obj := range objs {
			data, err := obj.MarshalJSON()
			if err != nil {
				return err
			}
			switch objects {
			case 0:
				buf.WriteString(`{"objects":[`)
			default:
				buf.WriteByte(',')
			}
			buf.Write(data)
			objects++
		}
		_, err := w.Write(buf.Bytes())
		return err
	})
	if err != nil {
		return err
	}

	// Close the objects array, then add the types and close the document.
	var buf bytes.Buffer
	sep := "{"
	if objects > 0 {
		buf.WriteString("]")
		sep = ","
	}
	if len(types) > 0 {
		buf.WriteString(sep + `"objectTypes":[`)
		for i, t := range types {
			data, err := t.MarshalJSON()
			if err != nil {
				return err
			}
			if i > 0 {
				buf.WriteByte(',')
			}
			buf.Write(data)
		}
		buf.WriteString("]")
		sep = ","
	}
	if sep == "{" {
		buf.WriteString("{")
	}
	buf.WriteString("}\n")
	_, err = w.Write(buf.Bytes())
	return err
}
