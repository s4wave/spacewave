package kvtx_block_okra

// clonePageEntries gives a new page independent, mutable entries while packing
// their headers and byte fields into page-local allocations. Rebuilt pages must
// not share Entry objects, inline blobs, refs or child pages: retained cursors
// may still read or update the old page. This cloning replaces allocation
// layout, not CloneVT semantics or the durable encoding. Call only with the new
// page's private pointer slice.
func clonePageEntries(entries []*Entry) {
	// Size one backing allocation for every entry's byte fields.
	bytesNeeded := 0
	for _, entry := range entries {
		if entry != nil {
			bytesNeeded += len(entry.Key) + len(entry.Hash) + len(entry.unknownFields)
		}
	}
	owned := make([]Entry, len(entries))
	storage := make([]byte, bytesNeeded)

	// Copy each byte field into the shared allocation.
	copyBytes := func(src []byte) []byte {
		// Leave a nil field nil.
		if src == nil {
			return nil
		}
		n := len(src)
		dst := storage[:n:n]
		copy(dst, src)
		storage = storage[n:]
		return dst
	}

	// Clone every entry into the owned slice.
	for i, src := range entries {
		if src == nil {
			continue
		}
		dst := &owned[i]
		*dst = *src
		dst.Key = copyBytes(src.Key)
		dst.Hash = copyBytes(src.Hash)
		dst.unknownFields = copyBytes(src.unknownFields)
		dst.ChildRef = src.ChildRef.CloneVT()
		dst.ValueRef = src.ValueRef.CloneVT()
		if m, ok := src.ValueBlobPresence.(*Entry_ValueBlob); ok && m != nil {
			dst.ValueBlobPresence = m.CloneVT()
		} else {
			dst.ValueBlobPresence = nil
		}
		// An embedded child page belongs to its child cursor, which places
		// it on the new page with SetAsSubBlock.
		dst.ChildPage = nil
		entries[i] = dst
	}
}
