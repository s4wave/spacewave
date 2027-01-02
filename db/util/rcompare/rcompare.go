package rcompare

import (
	"bytes"
	"io"
)

// compareSize is how much of each reader one comparison covers.
const compareSize = 32 * 1024

// CompareReadersEqual compares the contents of two readers for equality. How
// each reader splits its contents between reads does not matter.
func CompareReadersEqual(r1, r2 io.Reader) (bool, error) {
	buf1 := make([]byte, compareSize)
	buf2 := make([]byte, compareSize)
	for {
		// Fill both buffers, which only the end of a reader leaves short.
		n1, err := readBlock(r1, buf1)
		if err != nil {
			return false, err
		}
		n2, err := readBlock(r2, buf2)
		if err != nil {
			return false, err
		}

		// Stop at the first difference or at the end of both readers.
		if !bytes.Equal(buf1[:n1], buf2[:n2]) {
			return false, nil
		}
		if n1 < len(buf1) {
			return true, nil
		}
	}
}

// readBlock reads until buf is full or r ends, and returns the bytes read. It
// returns every error but io.EOF, so a reader that fails part way, such as with
// io.ErrUnexpectedEOF, never passes for one that ended there.
func readBlock(r io.Reader, buf []byte) (int, error) {
	var n int
	for n < len(buf) {
		rn, err := r.Read(buf[n:])
		n += rn
		if err == io.EOF {
			break
		}
		if err != nil {
			return n, err
		}
	}
	return n, nil
}
