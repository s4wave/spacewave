package block_store_gdrive

import (
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
)

// driveFile is the Drive file resource, as sent and received.
type driveFile struct {
	// ID is the file's Drive ID.
	ID string
	// Name is the file's name.
	Name string
	// MimeType is the file's MIME type.
	MimeType string
	// Parents are the IDs of the folders holding the file.
	Parents []string
	// Size is the file's size in bytes, as Drive reports it.
	Size string
	// MD5Checksum is the hex MD5 Drive reports of the content.
	MD5Checksum string
	// AppProperties are the app properties attached to the file.
	AppProperties map[string]string
	// CreatedTime is when the file was created, as Drive reports it.
	CreatedTime string
}

// size returns the file's size, or -1 when Drive reported none.
func (f *driveFile) size() int64 {
	n, err := strconv.ParseInt(f.Size, 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// created returns the file's creation time, zero when unknown.
func (f *driveFile) created() time.Time {
	t, _ := time.Parse(time.RFC3339Nano, f.CreatedTime)
	return t
}

// marshal encodes the metadata a create sends: the name, type, parents and
// appProperties.
func (f *driveFile) marshal() []byte {
	// Set the scalar fields Drive accepts on create.
	var a fastjson.Arena
	o := a.NewObject()
	o.Set("name", a.NewString(f.Name))
	o.Set("mimeType", a.NewString(f.MimeType))

	// Set the parent folders.
	parents := a.NewArray()
	for i, id := range f.Parents {
		parents.SetArrayItem(i, a.NewString(id))
	}
	o.Set("parents", parents)

	// Set the appProperties in key order.
	if len(f.AppProperties) != 0 {
		props := a.NewObject()
		for _, k := range slices.Sorted(maps.Keys(f.AppProperties)) {
			props.Set(k, a.NewString(f.AppProperties[k]))
		}
		o.Set("appProperties", props)
	}
	return o.MarshalTo(nil)
}

// parseFile reads a file resource out of a parsed answer.
func parseFile(v *fastjson.Value) *driveFile {
	// Read the scalar fields.
	f := &driveFile{
		ID:          string(v.GetStringBytes("id")),
		Name:        string(v.GetStringBytes("name")),
		MimeType:    string(v.GetStringBytes("mimeType")),
		Size:        string(v.GetStringBytes("size")),
		MD5Checksum: string(v.GetStringBytes("md5Checksum")),
		CreatedTime: string(v.GetStringBytes("createdTime")),
	}

	// Read the parents and appProperties.
	for _, p := range v.GetArray("parents") {
		f.Parents = append(f.Parents, string(p.GetStringBytes()))
	}
	if props := v.GetObject("appProperties"); props != nil {
		f.AppProperties = make(map[string]string, props.Len())
		props.Visit(func(k []byte, pv *fastjson.Value) {
			f.AppProperties[string(k)] = string(pv.GetStringBytes())
		})
	}
	return f
}

// parseFileBytes parses an answer holding one file resource.
func parseFileBytes(data []byte) (*driveFile, error) {
	var p fastjson.Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return nil, errors.Wrapf(err, "google drive answer %q", data)
	}
	return parseFile(v), nil
}

// parsePage parses a files.list answer into its files and next page token.
func parsePage(data []byte) ([]*driveFile, string, error) {
	// Parse the page.
	var p fastjson.Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return nil, "", errors.Wrap(err, "google drive file list")
	}

	// Read its files and token.
	items := v.GetArray("files")
	files := make([]*driveFile, 0, len(items))
	for _, item := range items {
		files = append(files, parseFile(item))
	}
	return files, string(v.GetStringBytes("nextPageToken")), nil
}

// parseErrorBody reads the reason and message of a Drive error body; a body
// that is not one reads as empty.
func parseErrorBody(data []byte) (reason, message string) {
	// Parse the body, which a proxy may have replaced with text.
	var p fastjson.Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return "", ""
	}

	// Prefer the first error item over the summary message.
	message = string(v.GetStringBytes("error", "message"))
	if items := v.GetArray("error", "errors"); len(items) != 0 {
		reason = string(items[0].GetStringBytes("reason"))
		message = string(items[0].GetStringBytes("message"))
	}
	return reason, message
}
