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

// Package jc implements the JC (Jump Condition) content-defined chunking algorithm.
//
// This file is from https://raw.githubusercontent.com/PlakarKorp/go-cdc-chunkers/423839/chunkers/jc/jc.go and is licensed under the ISC license, shown above.
//
// It has been modified to have a simplified API.
package jc

import (
	"encoding/binary"
	"errors"
	"math/bits"
	"sync"

	"github.com/zeebo/blake3"
)

// Invalid chunk size option errors.
var (
	// ErrTargetSize reports an out-of-range target size.
	ErrTargetSize = errors.New("TargetSize is required and must be 64B <= TargetSize <= 1GB")
	// ErrMinSize reports an out-of-range or too large minimum size.
	ErrMinSize = errors.New("MinSize is required and must be 64B <= MinSize <= 1GB && MinSize < TargetSize")
	// ErrMaxSize reports an out-of-range or too small maximum size.
	ErrMaxSize = errors.New("MaxSize is required and must be 64B <= MaxSize <= 1GB && MaxSize > TargetSize")
)

// Default chunking parameters.
const (
	// DefaultMinSize is the default minimum chunk size (2KB).
	DefaultMinSize uint64 = 2 * 1024
	// DefaultMaxSize is the default maximum chunk size (64KB).
	DefaultMaxSize uint64 = 64 * 1024
	// DefaultTargetSize is the default target chunk size (8KB).
	DefaultTargetSize uint64 = 8 * 1024
)

// nonceBlake3Context is the blake3 nonce constant.
// Do not change nonceBlake3Context.
const nonceBlake3Context = "aperturerobotics/hydra 2025-08-10 jc nonce v1."

// gLen is the length of G.
const gLen = 256

// Inclusive limits for every chunk size option.
const (
	// sizeLowerBound is the smallest allowed chunk size option (64B).
	sizeLowerBound uint64 = 64
	// sizeUpperBound is the largest allowed chunk size option (1GB).
	sizeUpperBound uint64 = 1024 * 1024 * 1024
)

// maskWidth is the bit width of the fingerprint masks.
const maskWidth = 64

// defaultG returns the pre-computed G table used when no key is given.
var defaultG = sync.OnceValue(func() []uint64 {
	out := make([]uint64, gLen)
	hashKeyForG([]byte("default G value for jc cdc"), out)
	return out
})

// hashKeyForG derives G table entries from key into out, filling at most gLen entries.
func hashKeyForG(key []byte, out []uint64) {
	var digest [8 * gLen]byte
	blake3.DeriveKey(nonceBlake3Context, key, digest[:])
	for i := range min(len(out), gLen) {
		out[i] = binary.LittleEndian.Uint64(digest[i*8:])
	}
}

// generateSpacedMask returns a mask with oneCount bits spread evenly from the top of a totalBits-wide word.
func generateSpacedMask(oneCount int, totalBits int) uint64 {
	// Handle empty and saturated masks before spacing their bits.
	if oneCount >= totalBits {
		return ^uint64(0)
	}
	if oneCount <= 0 {
		return 0
	}

	// Distribute the boundary bits evenly across the mask width.
	step := totalBits / oneCount
	var mask uint64
	for i := range oneCount {
		mask |= 1 << (totalBits - 1 - i*step)
	}
	return mask
}

// embedMask returns maskC with its least significant set bit cleared.
func embedMask(maskC uint64) uint64 {
	return maskC & (maskC - 1)
}

// validSize reports whether size lies within the allowed chunk size range.
func validSize(size uint64) bool {
	return size >= sizeLowerBound && size <= sizeUpperBound
}

// JC holds the parameters of the JC chunking algorithm.
type JC struct {
	// G is the per-byte fingerprint gear table.
	G [gLen]uint64
	// maskC is the boundary mask.
	maskC uint64
	// maskJ is the jump mask embedded in maskC.
	maskJ uint64
	// jumpLength is the number of bytes skipped on a jump match.
	jumpLength int
	// minSize is the minimum chunk size.
	minSize int
	// maxSize is the maximum chunk size.
	maxSize int
	// targetSize is the target chunk size.
	targetSize int
}

// NewJC constructs the JC with the default parameters.
func NewJC() (*JC, error) {
	return NewWithOptions(DefaultMinSize, DefaultMaxSize, DefaultTargetSize, nil)
}

// NewWithOptions constructs the JC with the given options.
func NewWithOptions(minSize, maxSize, targetSize uint64, key []byte) (*JC, error) {
	// Validate chunk size bounds before deriving masks and jump parameters.
	switch {
	case !validSize(targetSize):
		return nil, ErrTargetSize
	case !validSize(minSize) || minSize >= targetSize:
		return nil, ErrMinSize
	case !validSize(maxSize) || maxSize <= targetSize:
		return nil, ErrMaxSize
	}

	// Derive the masks from floor(log2(targetSize)); the jump mask drops the lowest
	// boundary bit, which makes the jump distance 2^cOnes.
	cOnes := bits.Len64(targetSize) - 2
	maskC := generateSpacedMask(cOnes, maskWidth)
	c := &JC{
		maskC:      maskC,
		maskJ:      embedMask(maskC),
		jumpLength: 1 << cOnes,
		minSize:    int(minSize),    //nolint:gosec
		maxSize:    int(maxSize),    //nolint:gosec
		targetSize: int(targetSize), //nolint:gosec
	}

	// Populate the gear table from the caller key or the cached default.
	if len(key) == 0 {
		copy(c.G[:], defaultG())
	} else {
		hashKeyForG(key, c.G[:])
	}
	return c, nil
}

// Algorithm implements the JC algorithm as a top-level function.
func Algorithm(data []byte, n int, G []uint64, maskC, maskJ uint64, jumpLength, minSize, maxSize, targetSize int) int {
	// Bound the JC scan by the target and maximum chunk sizes.
	if n <= targetSize {
		return n
	}
	n = min(n, maxSize)

	// Scan from minSize for a boundary, jumping ahead on jump-mask matches.
	var fp uint64
	i := minSize
	for i < n {
		fp = (fp << 1) + G[data[i]]
		switch {
		case fp&maskJ != 0:
			i++
		case fp&maskC == 0:
			return i
		default:
			fp = 0
			i += jumpLength
		}
	}
	return min(i, n)
}

// Algorithm implements the JC algorithm.
func (c *JC) Algorithm(data []byte, n int) int {
	return Algorithm(data, n, c.G[:], c.maskC, c.maskJ, c.jumpLength, c.minSize, c.maxSize, c.targetSize)
}
