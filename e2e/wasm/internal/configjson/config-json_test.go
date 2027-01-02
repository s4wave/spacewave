//go:build !js

package configjson

import (
	"testing"

	"github.com/aperturerobotics/fastjson"
)

type jsonMarshaler []byte

func (m jsonMarshaler) MarshalJSON() ([]byte, error) {
	return []byte(m), nil
}

func TestMarshalCanonicalSortsObjectsRecursively(t *testing.T) {
	got, err := MarshalCanonical(jsonMarshaler(`{"z":2,"nested":{"b":true,"a":[{"d":"x","c":1}]},"a":null}`))
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"a":null,"nested":{"a":[{"c":1,"d":"x"}],"b":true},"z":2}`
	if string(got) != want {
		t.Fatalf("canonical json mismatch:\ngot:  %s\nwant: %s", got, want)
	}
}

func TestMarshalCanonicalWritesJSONEscapes(t *testing.T) {
	// Canonicalize a key and a value that Go quoting would escape its own way.
	const text = "\x01\a\v\x7f\u200b\U000e0001\U0001f600\"\\"
	var arena fastjson.Arena
	source := arena.NewObject()
	source.Set(text, arena.NewString(text))
	got, err := MarshalCanonical(jsonMarshaler(source.MarshalTo(nil)))
	if err != nil {
		t.Fatal(err)
	}

	// A JSON parser reads the same key and value back.
	var parser fastjson.Parser
	value, err := parser.ParseBytes(got)
	if err != nil {
		t.Fatalf("parse canonical json %q: %v", got, err)
	}
	if back := string(value.GetStringBytes(text)); back != text {
		t.Fatalf("canonical json %s read back %q, want %q", got, back, text)
	}
}
