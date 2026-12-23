package jsonschema

import (
	"bytes"
	"cmp"
	"errors"
	"slices"
	"strings"

	lib "github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

// Schema is a compiled schema, got from Registry.Schema. It is immutable and
// safe for concurrent use.
type Schema struct {
	ref      string
	compiled *lib.Schema
}

// Ref is the reference the schema was compiled from: its $id, with the
// JSON-pointer fragment when one was given.
func (s *Schema) Ref() string { return s.ref }

// Validate decodes b as one JSON value and validates it. It returns nil when b
// is valid, and otherwise a *ValidationError. JSON that does not parse, and
// anything but whitespace after the value, is one error at pointer "" with
// keyword "json". Numbers are decoded exactly (as json.Number), so a large
// integer is compared at its full precision.
func (s *Schema) Validate(b []byte) error {
	v, err := decode(b)
	if err != nil {
		return &ValidationError{Errors: []Error{{Pointer: "", Keyword: "json", Message: err.Error()}}}
	}
	err = s.compiled.Validate(v)
	if err == nil {
		return nil
	}
	var verr *lib.ValidationError
	if !errors.As(err, &verr) {
		return err
	}
	return fromLibrary(verr)
}

// decode reads exactly one JSON value with the wrapped library's decoder, which
// keeps numbers exact and refuses trailing data.
func decode(b []byte) (any, error) {
	return lib.UnmarshalJSON(bytes.NewReader(b))
}

// ValidationError is a failed validation: the leaf failures, in a fixed order
// (by pointer, then keyword, then message, then properties). It marshals to JSON
// as {"errors":[{"pointer":…,"keyword":…,"message":…,"properties":[…]}]}, where
// "properties" is present only on a failure that names properties.
type ValidationError struct {
	Errors []Error `json:"errors"`
}

// Error is one failure.
type Error struct {
	// Pointer is the instance location as an RFC 6901 JSON pointer: "" for
	// the root, each token escaped ("/a~1b/0" for index 0 of key "a/b"). A
	// required failure points at the object that lacks the property.
	Pointer string `json:"pointer"`
	// Keyword is the failing keyword, such as "required", "type" or "format".
	Keyword string `json:"keyword"`
	// Message is the wrapped library's message.
	Message string `json:"message"`
	// Properties names, sorted, the properties a failure is about, for the
	// keywords that point at an object rather than at the property: the
	// missing ones of a required or dependentRequired failure, and the ones
	// not allowed by additionalProperties. Any other failure leaves it empty.
	// Join Pointer with each name, escaped as an RFC 6901 token, to reach the
	// property itself.
	Properties []string `json:"properties,omitempty"`
}

// Error gives one line per failure: the quoted pointer, the keyword and the
// message.
func (e *ValidationError) Error() string {
	var sb strings.Builder
	for i, f := range e.Errors {
		if i > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(f.String())
	}
	return sb.String()
}

// String gives the failure as `"<pointer>" <keyword>: <message>`.
func (f Error) String() string {
	return quote(f.Pointer) + " " + f.Keyword + ": " + f.Message
}

func quote(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

var printer = message.NewPrinter(language.English)

func fromLibrary(root *lib.ValidationError) *ValidationError {
	var out []Error
	var walk func(*lib.ValidationError)
	walk = func(e *lib.ValidationError) {
		if len(e.Causes) > 0 {
			for _, c := range e.Causes {
				walk(c)
			}
			return
		}
		out = append(out, Error{
			Pointer:    pointer(e.InstanceLocation),
			Keyword:    keyword(e.ErrorKind),
			Message:    e.ErrorKind.LocalizedString(printer),
			Properties: properties(e.ErrorKind),
		})
	}
	walk(root)
	slices.SortStableFunc(out, func(a, b Error) int {
		return cmp.Or(
			strings.Compare(a.Pointer, b.Pointer),
			strings.Compare(a.Keyword, b.Keyword),
			strings.Compare(a.Message, b.Message),
			slices.Compare(a.Properties, b.Properties),
		)
	})
	return &ValidationError{Errors: out}
}

// properties returns, sorted and copied, the property names a failure is
// about, or nil for a kind that names none.
func properties(k lib.ErrorKind) []string {
	var names []string
	switch k := k.(type) {
	case *kind.Required:
		names = k.Missing
	case *kind.AdditionalProperties:
		names = k.Properties
	case *kind.DependentRequired:
		names = k.Missing
	}
	if len(names) == 0 {
		return nil
	}
	names = slices.Clone(names)
	slices.Sort(names)
	return names
}

// pointer writes instance-location tokens as an RFC 6901 pointer.
func pointer(tokens []string) string {
	var sb strings.Builder
	for _, t := range tokens {
		sb.WriteByte('/')
		sb.WriteString(strings.ReplaceAll(strings.ReplaceAll(t, "~", "~0"), "/", "~1"))
	}
	return sb.String()
}

// keyword names the failing keyword: the first token of the kind's keyword
// path, or for the kinds that have none, the keyword they stand for.
func keyword(k lib.ErrorKind) string {
	if p := k.KeywordPath(); len(p) > 0 {
		return p[0]
	}
	switch k.(type) {
	case *kind.FalseSchema:
		return "false"
	case *kind.Not:
		return "not"
	case *kind.RefCycle:
		return "$ref"
	case *kind.InvalidJsonValue:
		return "json"
	}
	return ""
}
