package paper_printer_ipp

import (
	"bufio"
	"encoding/binary"
	"io"
	"iter"

	"github.com/pkg/errors"
)

// maxAttributeBytes bounds the attributes of one response.
const maxAttributeBytes = 4 << 20

// Message is an IPP request or response without its document.
type Message struct {
	// Code is the operation of a request or the status of a response.
	Code uint16
	// RequestID pairs a response with its request.
	RequestID int32
	// Groups contains the attribute groups in order.
	Groups []*Group
}

// AddGroup adds an attribute group after the others.
func (m *Message) AddGroup(group *Group) {
	m.Groups = append(m.Groups, group)
}

// GroupsOf returns every group with tag in order.
func (m *Message) GroupsOf(tag Tag) iter.Seq[*Group] {
	return func(yield func(*Group) bool) {
		for _, group := range m.Groups {
			if group.Tag == tag && !yield(group) {
				return
			}
		}
	}
}

// Group returns the first group with tag, or an empty one that is not part of
// the message.
func (m *Message) Group(tag Tag) *Group {
	for group := range m.GroupsOf(tag) {
		return group
	}
	return &Group{Tag: tag}
}

// Marshal encodes the message as IPP 1.1, which every printer accepts.
func (m *Message) Marshal() []byte {
	// Write the fixed header.
	out := []byte{1, 1}
	out = binary.BigEndian.AppendUint16(out, m.Code)
	out = binary.BigEndian.AppendUint32(out, uint32(m.RequestID)) //nolint:gosec // two's complement on the wire.

	// Write each group. Further values of an attribute have an empty name.
	for _, group := range m.Groups {
		out = append(out, byte(group.Tag))
		for _, attribute := range group.attributes {
			name := attribute.name
			for _, value := range attribute.values {
				out = append(out, byte(value.Tag))
				out = appendField(out, []byte(name))
				out = appendField(out, value.Data)
				name = ""
			}
		}
	}
	return append(out, byte(TagEnd))
}

// ReadMessage decodes one message and leaves any document unread in r.
// Collection members appear as attributes with an empty or member name, which
// no caller asks for.
func ReadMessage(r *bufio.Reader) (*Message, error) {
	// Read the fixed header, whose version does not change the encoding.
	var header [8]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, errors.Wrap(err, "read ipp header")
	}
	m := &Message{
		Code:      binary.BigEndian.Uint16(header[2:4]),
		RequestID: int32(binary.BigEndian.Uint32(header[4:8])), //nolint:gosec // two's complement on the wire.
	}

	// Read tags until the end of the attributes.
	budget := maxAttributeBytes
	var group *Group
	for {
		b, err := r.ReadByte()
		if err != nil {
			return nil, errors.Wrap(err, "read ipp tag")
		}
		tag := Tag(b)
		if tag == TagEnd {
			return m, nil
		}
		if tag < firstValueTag {
			group = &Group{Tag: tag}
			m.AddGroup(group)
			budget--
			if budget < 0 {
				return nil, errors.New("ipp attributes are too long")
			}
			continue
		}
		if group == nil {
			return nil, errors.New("ipp value outside a group")
		}

		// Read the value and add it to its attribute, or to the one before it
		// when it has no name.
		name, err := readField(r, &budget)
		if err != nil {
			return nil, err
		}
		data, err := readField(r, &budget)
		if err != nil {
			return nil, err
		}
		value := Value{Tag: tag, Data: data}
		if len(name) != 0 {
			group.Add(string(name), value)
			continue
		}
		if len(group.attributes) == 0 {
			return nil, errors.New("ipp value without a name")
		}
		last := &group.attributes[len(group.attributes)-1]
		last.values = append(last.values, value)
	}
}

// appendField appends a length-prefixed field.
func appendField(out, field []byte) []byte {
	field = field[:min(len(field), 1<<15-1)]
	out = binary.BigEndian.AppendUint16(out, uint16(len(field))) //nolint:gosec // bounded above.
	return append(out, field...)
}

// readField reads a length-prefixed field and charges it to budget.
func readField(r io.Reader, budget *int) ([]byte, error) {
	// Read the length and refuse a response that never ends.
	var size [2]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return nil, errors.Wrap(err, "read ipp length")
	}
	n := int(binary.BigEndian.Uint16(size[:]))
	*budget -= n + len(size)
	if *budget < 0 {
		return nil, errors.New("ipp attributes are too long")
	}

	// Read the bytes.
	field := make([]byte, n)
	if _, err := io.ReadFull(r, field); err != nil {
		return nil, errors.Wrap(err, "read ipp value")
	}
	return field, nil
}
