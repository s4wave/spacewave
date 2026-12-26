package spacewave_chat_content

import (
	"strings"
	"unicode/utf8"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
)

// contentJSONParserPool reuses the parsers of validateContentJSON.
var contentJSONParserPool fastjson.ParserPool

// validateContentJSON checks that content is a bounded UTF-8 JSON object. Its
// errors name the content by kind.
func validateContentJSON(kind, content string) error {
	// Bound the content before parsing it.
	if len(content) > 64*1024 || !utf8.ValidString(content) {
		return errors.New(kind + " content exceeds its bounds or is not UTF-8")
	}

	// Parse the content, which must be one object.
	p := contentJSONParserPool.Get()
	defer contentJSONParserPool.Put(p)
	value, err := p.Parse(content)
	if err != nil {
		return errors.Wrap(err, "parse "+kind+" content")
	}
	if value.Type() != fastjson.TypeObject {
		return errors.New(kind + " content must be a JSON object")
	}
	return nil
}

// Validate checks the protocol type and bounded JSON body before storage.
func (e *ChatEvent) Validate() error {
	// Require a bounded UTF-8 protocol type for the chat event.
	if e.GetType() == "" || len(e.GetType()) > 255 || strings.ContainsRune(e.GetType(), 0) || !utf8.ValidString(e.GetType()) {
		return errors.New("chat event requires a bounded protocol type")
	}

	// Validate the chat event body as a bounded JSON object.
	if err := validateContentJSON("chat event", e.GetContentJson()); err != nil {
		return err
	}
	return e.GetRelation().Validate()
}

// Validate checks one optional relationship expressed in native message keys.
func (r *ChatRelation) Validate() error {
	if r == nil {
		return nil
	}
	if len(r.GetType()) > 255 || len(r.GetKey()) > 4096 || len(r.GetTargetKey()) > 4096 || len(r.GetReplyToKey()) > 4096 {
		return errors.New("chat relationship is incomplete or exceeds its bounds")
	}
	if (r.GetType() == "") != (r.GetTargetKey() == "") || r.GetTargetKey() == "" && r.GetReplyToKey() == "" {
		return errors.New("chat relationship is incomplete or exceeds its bounds")
	}
	return nil
}
