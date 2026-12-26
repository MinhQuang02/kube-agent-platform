// Package strictjson decodes the requests of agents, which the data plane
// authorizes by what it decodes but forwards as they were sent.
//
// A document that two parsers read differently would let an agent show the
// platform one request and the upstream server another. JSON leaves two such
// gaps. Parsers keep the first, the last or no value of a repeated name, and
// some match names regardless of case, so that "method" and "METHOD" in one
// object may name one field or two. Documents that use either are rejected.
package strictjson

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// Unmarshal decodes a JSON document into v. It fails if an object at any depth
// repeats a name, if several names of an object match the same struct field
// when case, dashes and underscores are ignored, and if the document is not
// valid UTF-8. A single name that matches a field in this way sets the field.
//
// Escaped surrogates without a pair are accepted, since clients produce them
// when they truncate text.
func Unmarshal(data []byte, v any) error {
	if !utf8.Valid(data) {
		return errors.New("the document is not valid UTF-8")
	}
	return jsonv2.Unmarshal(data, v, jsonv2.MatchCaseInsensitiveNames(true), jsontext.AllowInvalidUTF8(true))
}

// CheckNames returns an error if two names of an object differ only by case.
// It checks objects that are decoded into maps, for which Unmarshal cannot know
// whether the receiver tells such names apart.
func CheckNames(object map[string]any) error {
	seen := make(map[string]string, len(object))
	for _, name := range slices.Sorted(maps.Keys(object)) {
		folded := strings.ToLower(strings.ToUpper(name))
		if other, ok := seen[folded]; ok {
			return fmt.Errorf("the names %q and %q differ only by case", other, name)
		}
		seen[folded] = name
	}
	return nil
}
