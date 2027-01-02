/*
 * Copyright (c) 2024 Gilles Chehade <gilles@poolp.org>
 *
 * Permission to use, copy, modify, and distribute this software for any
 * purpose with or without fee is hereby granted, provided that the above
 * copyright notice and this permission notice appear in all copies.
 *
 * THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
 * WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
 * MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
 * ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
 * WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
 * ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
 * OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.
 */

package jc

import (
	"errors"
	"io"

	"github.com/aperturerobotics/util/scrub"
)

// ErrBufferFull is returned if the chunker window filled without a chunk
// ready, which the buffer sizing makes unreachable.
var ErrBufferFull = errors.New("jc: chunker buffer full without a complete chunk")

// Chunker wraps JC to provide streaming chunking functionality.
type Chunker struct {
	// jc is the chunking algorithm.
	jc *JC
	// reader is the source stream.
	reader io.Reader
	// buf is the sliding window buffer.
	buf []byte
	// bufLen is the current valid data length in buf.
	bufLen int
	// bufPos is the current read position in buf.
	bufPos int
	// pos is the absolute position in the stream.
	pos uint64
	// eof is set once reader has returned io.EOF.
	eof bool
}

// NewChunker creates a new streaming chunker with the default parameters.
func NewChunker(reader io.Reader) (*Chunker, error) {
	return NewChunkerWithOptions(reader, DefaultMinSize, DefaultMaxSize, DefaultTargetSize, nil)
}

// NewChunkerWithOptions creates a new streaming chunker with the given options.
func NewChunkerWithOptions(reader io.Reader, minSize, maxSize, targetSize uint64, key []byte) (*Chunker, error) {
	jc, err := NewWithOptions(minSize, maxSize, targetSize, key)
	if err != nil {
		return nil, err
	}
	return &Chunker{jc: jc, reader: reader, buf: make([]byte, jc.maxSize+jc.minSize)}, nil
}

// Reset clears the internal buffers and resets the chunker state to release memory.
// The chunker can be reused after calling Reset with the same reader and options.
func (c *Chunker) Reset() {
	scrub.Scrub(c.buf)
	*c = Chunker{jc: c.jc, reader: c.reader, buf: c.buf}
}

// Next returns the position and length of the next chunk of data. If an error
// occurs while reading, the error is returned. Afterwards, the state of the
// current chunk is undefined. When the last chunk has been returned, all
// subsequent calls yield an io.EOF error.
func (c *Chunker) Next(data []byte) (Chunk, error) {
	// Fill the window until it holds a boundary, maxSize bytes, or the reader
	// ends. A search rescans the window from minSize, so after one that found no
	// boundary the next waits until the window doubled: short reads then cost
	// one pass over the chunk in all, rather than one pass each. A boundary's
	// place depends only on the bytes before it, never on when it was searched.
	var chunkSize int
	searchAt := c.jc.targetSize + 1
	for {
		// Search the window once it is long enough to hold a boundary.
		available := c.bufLen - c.bufPos
		if c.eof || available >= searchAt {
			chunkSize = c.jc.Algorithm(c.buf[c.bufPos:c.bufLen], available)
			if c.eof || chunkSize < available || available >= c.jc.maxSize {
				break
			}
			searchAt = min(2*available, c.jc.maxSize)
		}

		// Compact once a quarter of the buffer is consumed, everything has
		// been emitted, or the buffer is full. A full buffer must compact so
		// the window holds all maxSize bytes a boundary may need.
		if c.bufPos > len(c.buf)/4 || c.bufPos == c.bufLen || (c.bufPos > 0 && c.bufLen == len(c.buf)) {
			c.bufLen = copy(c.buf, c.buf[c.bufPos:c.bufLen])
			c.bufPos = 0
		}

		// A full buffer at position zero holds maxSize+minSize bytes, which the
		// search above always cuts, so reaching here is an invariant
		// violation. Fail instead of cutting a chunk the content did not
		// define, which would break deduplication.
		if c.bufLen == len(c.buf) {
			return Chunk{}, ErrBufferFull
		}

		// Append the next read, remembering EOF and surfacing other errors.
		n, err := c.reader.Read(c.buf[c.bufLen:])
		c.bufLen += n
		if err == io.EOF {
			c.eof = true
		} else if err != nil {
			return Chunk{}, err
		}
	}

	// Take the chunk, copying into data when it is large enough and otherwise
	// exposing the internal buffer, which the caller must not modify.
	if c.bufLen == c.bufPos {
		return Chunk{}, io.EOF
	}
	chunkData := c.buf[c.bufPos : c.bufPos+chunkSize]
	if len(data) >= chunkSize {
		chunkData = data[:copy(data, chunkData)]
	}

	// Emit the chunk and advance past it.
	chunk := Chunk{Start: c.pos, Length: chunkSize, Data: chunkData}
	c.bufPos += chunkSize
	c.pos += uint64(chunkSize) //nolint:gosec
	return chunk, nil
}
