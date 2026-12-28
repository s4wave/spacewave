package gdrivetest

import (
	"crypto/md5" //nolint:gosec // Drive reports each file's MD5 as md5Checksum.
	"encoding/hex"
	"time"
)

// File is a stored file or folder.
type File struct {
	// ID is the file's Drive ID.
	ID string
	// Name is the file's name.
	Name string
	// MimeType is the file's MIME type.
	MimeType string
	// Parents are the IDs of the folders holding the file.
	Parents []string
	// Data is the file's content.
	Data []byte
	// AppProperties are the app properties stored with the file.
	AppProperties map[string]string
	// Created is when the file was created.
	Created time.Time
	// Trashed reports that the file is in the trash.
	Trashed bool
}

// MD5 returns the hex MD5 of the file's data.
func (f *File) MD5() string {
	sum := md5.Sum(f.Data) //nolint:gosec // Drive reports each file's MD5 as md5Checksum.
	return hex.EncodeToString(sum[:])
}
