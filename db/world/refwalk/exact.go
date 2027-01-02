package refwalk

import (
	"reflect"
	"strconv"
	"strings"

	"github.com/aperturerobotics/protobuf-go-lite/encoding/protowire"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// ErrInexactDecode is returned when bytes decode as a type that does not
// explain all of them: the decoded message kept fields its type does not
// declare, or its encoding is a different length than the bytes.
var ErrInexactDecode = errors.New("block decodes inexactly as its type")

// DecodeExact decodes data into blk and checks that blk's type explains every
// byte. A block written by its own type always decodes exactly. Bytes of
// another type, or of a newer schema, can decode without error while their
// refs sit in fields the type does not declare, so a walk that trusts such a
// decode misses those refs. DecodeExact returns ErrInexactDecode for them.
//
// The check has two parts. No message in the decoded tree may keep unknown
// fields. The canonical encoding must have the same length as data, which
// rules out repeated singular fields, explicit default values and padded
// varints. Lengths are compared rather than bytes because map entries
// marshal in no fixed order.
func DecodeExact(blk block.Block, data []byte) error {
	// Decode, then check the decoded tree and its encoded length.
	if err := blk.UnmarshalVT(data); err != nil {
		return err
	}
	if hasUnknownFields(reflect.ValueOf(blk)) {
		return errors.Wrap(ErrInexactDecode, "unknown fields")
	}
	n, err := encodedSize(blk)
	if err != nil {
		return err
	}
	if n != len(data) {
		return errors.Wrapf(ErrInexactDecode, "encodes to %d of %d bytes", n, len(data))
	}
	return nil
}

// sizer is a block that reports its encoded size, as protobuf-go-lite
// messages do.
type sizer interface {
	// SizeVT returns the length of the message's encoding.
	SizeVT() int
}

// encodedSize returns the length of blk's canonical encoding.
func encodedSize(blk block.Block) (int, error) {
	if s, ok := blk.(sizer); ok {
		return s.SizeVT(), nil
	}
	out, err := blk.MarshalVT()
	return len(out), err
}

// unknownFieldsName is the field in which protobuf-go-lite messages keep the
// bytes of fields their type does not declare.
const unknownFieldsName = "unknownFields"

// hasUnknownFields reports whether any message reachable from v keeps unknown
// fields.
func hasUnknownFields(v reflect.Value) bool {
	return !walkUnknownFields(v, nil, func([]protowire.Number, []byte) bool { return false })
}

// WalkUnknownFields calls visit with each message reachable from msg that
// keeps fields its type does not declare: the field numbers from msg down to
// that message, empty for msg itself, and the encoded fields it kept. It
// visits fields in declaration order and map values in no fixed order. visit
// must copy the path to keep it. The walk stops when visit returns false, and
// WalkUnknownFields then returns false.
func WalkUnknownFields(msg any, visit func(path []protowire.Number, fields []byte) bool) bool {
	return walkUnknownFields(reflect.ValueOf(msg), &[]protowire.Number{}, visit)
}

// walkUnknownFields visits the messages reachable from v that keep unknown
// fields, as WalkUnknownFields does. path, when not nil, holds the field
// numbers down to v; a nil path skips reading the struct tags. Decoded
// messages form a tree, so the walk needs no visited set. It reads the
// unexported unknown fields only through Len and Bytes, which reflect allows.
func walkUnknownFields(v reflect.Value, path *[]protowire.Number, visit func([]protowire.Number, []byte) bool) bool {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		return v.IsNil() || walkUnknownFields(v.Elem(), path, visit)
	case reflect.Struct:
		// Visit the message's own unknown fields, then descend into each
		// field under its protobuf field number.
		t := v.Type()
		for i := range t.NumField() {
			f, sf := v.Field(i), t.Field(i)
			if sf.Name == unknownFieldsName && f.Kind() == reflect.Slice {
				if f.Len() != 0 && !visitUnknownFields(path, f.Bytes(), visit) {
					return false
				}
				continue
			}
			if !walkFieldUnknownFields(f, sf, path, visit) {
				return false
			}
		}
	case reflect.Slice, reflect.Array:
		if !holdsMessages(v.Type().Elem()) {
			return true
		}
		for i := range v.Len() {
			if !walkUnknownFields(v.Index(i), path, visit) {
				return false
			}
		}
	case reflect.Map:
		if !holdsMessages(v.Type().Elem()) {
			return true
		}
		for it := v.MapRange(); it.Next(); {
			if !walkUnknownFields(it.Value(), path, visit) {
				return false
			}
		}
	}
	return true
}

// visitUnknownFields calls visit with the unknown fields of the message at
// path, or a nil path when the walk tracks none.
func visitUnknownFields(path *[]protowire.Number, fields []byte, visit func([]protowire.Number, []byte) bool) bool {
	if path == nil {
		return visit(nil, fields)
	}
	return visit(*path, fields)
}

// walkFieldUnknownFields walks the struct field f, declared as sf, with its
// protobuf field number appended to path while the walk is below it. A field
// without a number, such as a oneof interface, adds nothing: its wrapper
// struct's field carries the number.
func walkFieldUnknownFields(f reflect.Value, sf reflect.StructField, path *[]protowire.Number, visit func([]protowire.Number, []byte) bool) bool {
	// Walk without a path when the walk tracks none or the field has no
	// number.
	if path == nil {
		return walkUnknownFields(f, nil, visit)
	}
	num, ok := protobufFieldNumber(sf)
	if !ok {
		return walkUnknownFields(f, path, visit)
	}

	// Walk below the field's number and restore the path after.
	*path = append(*path, num)
	cont := walkUnknownFields(f, path, visit)
	*path = (*path)[:len(*path)-1]
	return cont
}

// protobufFieldNumber returns the field number in sf's protobuf struct tag,
// such as 2 in "bytes,2,opt,name=tx", or false when sf has none.
func protobufFieldNumber(sf reflect.StructField) (protowire.Number, bool) {
	// Read the tag, whose second element is the number.
	tag, ok := sf.Tag.Lookup("protobuf")
	if !ok {
		return 0, false
	}
	_, rest, _ := strings.Cut(tag, ",")
	numStr, _, _ := strings.Cut(rest, ",")
	num, err := strconv.ParseUint(numStr, 10, 32)
	if err != nil || num < uint64(protowire.MinValidNumber) || num > uint64(protowire.MaxValidNumber) {
		return 0, false
	}
	return protowire.Number(num), true
}

// holdsMessages reports whether values of type t can contain a message, so
// that a slice of bytes or scalars is skipped without visiting each element.
func holdsMessages(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Struct, reflect.Slice, reflect.Array, reflect.Map:
		return true
	}
	return false
}
