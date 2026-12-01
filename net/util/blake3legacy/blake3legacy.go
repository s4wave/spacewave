// Package blake3legacy reproduces the wrong BLAKE3 output of Spacewave browser
// builds compiled by GoScript v0.5.5, so a reader can open what those builds
// stored. Writers must never use it.
//
// GoScript v0.5.5 miscompiled zeebo/blake3 v0.2.4's compressAll: the chaining
// value it copied out through an unsafe [8]uint32 pointer became JavaScript
// undefined. Every input of 65 to 1024 bytes, including a derive-key context,
// therefore hashed wrong. Inputs of at most 64 bytes hashed correctly, and
// inputs over 1024 bytes threw, so the legacy builds stored nothing derived
// from them.
package blake3legacy

import (
	"encoding/binary"
	"math/bits"
)

// MaxInput is the longest input the legacy builds hashed.
const MaxInput = 1024

// blockLen is the BLAKE3 block length in bytes.
const blockLen = 64

// BLAKE3 domain flags.
const (
	flagChunkStart        = 1
	flagChunkEnd          = 2
	flagRoot              = 8
	flagDeriveKeyContext  = 32
	flagDeriveKeyMaterial = 64
)

// iv is the BLAKE3 initialization vector.
var iv = [8]uint32{
	0x6A09E667, 0xBB67AE85, 0x3C6EF372, 0xA54FF53A,
	0x510E527F, 0x9B05688C, 0x1F83D9AB, 0x5BE0CD19,
}

// msgPermutation is the BLAKE3 message word permutation between rounds.
var msgPermutation = [16]int{2, 6, 3, 10, 7, 0, 4, 13, 1, 11, 12, 5, 9, 14, 15, 8}

// Diverges reports whether the legacy builds hashed an input of n bytes
// differently from BLAKE3. A derivation diverges when its context or its
// material does.
func Diverges(n int) bool {
	return n > blockLen && n <= MaxInput
}

// Sum256 returns the legacy hash of in. It reports false when in is longer
// than MaxInput, since the legacy builds could not hash it.
func Sum256(in []byte) ([32]byte, bool) {
	if len(in) > MaxInput {
		return [32]byte{}, false
	}
	return hashChunk(in, iv, 0), true
}

// DeriveKey fills out, at most 32 bytes, with the legacy derive-key output
// for context and material. It reports false when out is longer than 32 bytes
// or an input is longer than MaxInput.
func DeriveKey(context string, material []byte, out []byte) bool {
	// Refuse what the legacy builds could not have derived.
	if len(out) > 32 || len(context) > MaxInput || len(material) > MaxInput {
		return false
	}

	// Key the material hash with the context hash, as BLAKE3 does.
	ctxKey := hashChunk([]byte(context), iv, flagDeriveKeyContext)
	var key [8]uint32
	for i := range key {
		key[i] = binary.LittleEndian.Uint32(ctxKey[4*i:])
	}
	sum := hashChunk(material, key, flagDeriveKeyMaterial)
	copy(out, sum[:])
	return true
}

// hashChunk hashes in, at most one 1024-byte chunk, as the root under key and
// flags. Full blocks compress correctly. When one did, the legacy build lost
// the chaining value it produced, and compressed the final block from an
// undefined one.
func hashChunk(in []byte, key [8]uint32, flags uint32) [32]byte {
	// Compress every full block but the last with a correct chaining value.
	cv := key
	f := flags | flagChunkStart
	for len(in) > blockLen {
		out := compress(cv, false, blockWords(in[:blockLen]), blockLen, f)
		copy(cv[:], out[:8])
		f &^= flagChunkStart
		in = in[blockLen:]
	}

	// Compress the final block as the root, from an undefined chaining
	// value if a full block came before it.
	undefined := f&flagChunkStart == 0
	out := compress(cv, undefined, blockWords(in), uint32(len(in)), f|flagChunkEnd|flagRoot) //nolint:gosec // len(in) <= blockLen
	var sum [32]byte
	for i := range 8 {
		binary.LittleEndian.PutUint32(sum[4*i:], out[i])
	}
	return sum
}

// blockWords reads a block of at most 64 bytes as little-endian words,
// zero-padded.
func blockWords(in []byte) [16]uint32 {
	// Pad the block with zeros, then read its words.
	var blk [blockLen]byte
	copy(blk[:], in)
	var m [16]uint32
	for i := range m {
		m[i] = binary.LittleEndian.Uint32(blk[4*i:])
	}
	return m
}

// compress is the BLAKE3 compression function. With undefined set it computes
// what the legacy build did with an undefined chaining value: in the first
// round's column step each a+b+x was NaN, which the uint32 conversion turned
// to zero, and each XOR read undefined as zero. Only the output's first eight
// words are used, so the feed-forward of cv is omitted.
func compress(cv [8]uint32, undefined bool, m [16]uint32, blen, flags uint32) [16]uint32 {
	s := [16]uint32{
		cv[0], cv[1], cv[2], cv[3], cv[4], cv[5], cv[6], cv[7],
		iv[0], iv[1], iv[2], iv[3], 0, 0, blen, flags,
	}
	for r := range 7 {
		if r == 0 && undefined {
			gUndefined(&s, 0, 4, 8, 12, m[1])
			gUndefined(&s, 1, 5, 9, 13, m[3])
			gUndefined(&s, 2, 6, 10, 14, m[5])
			gUndefined(&s, 3, 7, 11, 15, m[7])
		} else {
			g(&s, 0, 4, 8, 12, m[0], m[1])
			g(&s, 1, 5, 9, 13, m[2], m[3])
			g(&s, 2, 6, 10, 14, m[4], m[5])
			g(&s, 3, 7, 11, 15, m[6], m[7])
		}
		g(&s, 0, 5, 10, 15, m[8], m[9])
		g(&s, 1, 6, 11, 12, m[10], m[11])
		g(&s, 2, 7, 8, 13, m[12], m[13])
		g(&s, 3, 4, 9, 14, m[14], m[15])
		var next [16]uint32
		for i := range next {
			next[i] = m[msgPermutation[i]]
		}
		m = next
	}
	for i := range 8 {
		s[i] ^= s[i+8]
	}
	return s
}

// g is the BLAKE3 quarter-round mixing function.
func g(s *[16]uint32, a, b, c, d int, x, y uint32) {
	// Mix the column or diagonal with two message words.
	s[a] = s[a] + s[b] + x
	s[d] = bits.RotateLeft32(s[d]^s[a], -16)
	s[c] = s[c] + s[d]
	s[b] = bits.RotateLeft32(s[b]^s[c], -12)
	s[a] = s[a] + s[b] + y
	s[d] = bits.RotateLeft32(s[d]^s[a], -8)
	s[c] = s[c] + s[d]
	s[b] = bits.RotateLeft32(s[b]^s[c], -7)
}

// gUndefined is g where s[a] and s[b] hold undefined on entry: s[a]+s[b]+x
// becomes zero, and the XORs with s[a] and s[b] read them as zero.
func gUndefined(s *[16]uint32, a, b, c, d int, y uint32) {
	// Mix as g does, reading the undefined words as zero.
	s[a] = 0
	s[d] = bits.RotateLeft32(s[d], -16)
	s[c] = s[c] + s[d]
	s[b] = bits.RotateLeft32(s[c], -12)
	s[a] = s[a] + s[b] + y
	s[d] = bits.RotateLeft32(s[d]^s[a], -8)
	s[c] = s[c] + s[d]
	s[b] = bits.RotateLeft32(s[b]^s[c], -7)
}
