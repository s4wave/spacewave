package paper_printer_ipp

import "encoding/binary"

// Tag is an IPP delimiter or value tag (RFC 8010 section 3.5).
type Tag byte

const (
	// TagOperation starts the operation attributes.
	TagOperation Tag = 0x01
	// TagJob starts the attributes of one job.
	TagJob Tag = 0x02
	// TagEnd ends the attributes.
	TagEnd Tag = 0x03
	// TagPrinter starts the attributes of one printer.
	TagPrinter Tag = 0x04
	// TagInteger is a signed 32-bit number.
	TagInteger Tag = 0x21
	// TagBoolean is a one-byte truth value.
	TagBoolean Tag = 0x22
	// TagEnum is a signed 32-bit number from a registry.
	TagEnum Tag = 0x23
	// TagRange is a pair of signed 32-bit numbers.
	TagRange Tag = 0x33
	// TagName is a name in the request's language.
	TagName Tag = 0x42
	// TagKeyword is a registered word.
	TagKeyword Tag = 0x44
	// TagURI is a URI.
	TagURI Tag = 0x45
	// TagCharset is a character set name.
	TagCharset Tag = 0x47
	// TagLanguage is a natural language tag.
	TagLanguage Tag = 0x48
	// TagMimeType is a document's MIME type.
	TagMimeType Tag = 0x49

	// firstValueTag is the lowest value tag. Lower tags delimit groups.
	firstValueTag Tag = 0x10
)

// Value is one attribute value as it travels.
type Value struct {
	// Tag is the value's syntax.
	Tag Tag
	// Data is the value's bytes.
	Data []byte
}

// Text returns a value of a string syntax.
func Text(tag Tag, value string) Value {
	return Value{Tag: tag, Data: []byte(value)}
}

// Integer returns an integer or enum value.
func Integer(tag Tag, value int32) Value {
	return Value{Tag: tag, Data: binary.BigEndian.AppendUint32(nil, uint32(value))} //nolint:gosec // two's complement on the wire.
}

// Range returns a range of two numbers.
func Range(first, last int32) Value {
	data := binary.BigEndian.AppendUint32(nil, uint32(first))                            //nolint:gosec // two's complement on the wire.
	return Value{Tag: TagRange, Data: binary.BigEndian.AppendUint32(data, uint32(last))} //nolint:gosec // two's complement on the wire.
}

// Int returns an integer or enum value, or 0 for another syntax.
func (v Value) Int() int32 {
	if len(v.Data) != 4 {
		return 0
	}
	return int32(binary.BigEndian.Uint32(v.Data)) //nolint:gosec // two's complement on the wire.
}
