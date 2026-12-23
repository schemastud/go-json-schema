// Package schemagen writes draft 2020-12 schemas from Go types, for an API whose
// Go structs are the source. It reflects with github.com/invopop/jsonschema.
//
// A program reflects only over the types compiled into it, so this package has
// no command: the consumer writes its own, lists its types as Entries and calls
// Write (to write the files) or Check (in CI, to catch drift).
//
// The reflector is set so that the output is a schema package typegen can type:
//
//   - the root is the type itself (ExpandedStruct), not a $ref to it, and its
//     $id is the one the caller gives; $defs entries carry no $id (Anonymous);
//   - every named type it reaches is a $defs entry, named by its Go name, and a
//     $ref to it (DoNotReference off); two types of one name are refused;
//   - a struct is additionalProperties: false (AllowAdditionalProperties off);
//   - a field is required unless its json tag says omitempty
//     (RequiredFromJSONSchemaTags off), and a pointer adds no null;
//   - json tags name the fields; the jsonschema tag gives description, example,
//     format, enum and bounds; doc comments are not read (no CommentMap);
//   - time.Time is a string with format: date-time;
//   - the root's title is the Go type's name, which typegen names the root by.
//
// The jsonschema tag's nullable, oneof_* and anyof_* options, an interface
// field and a protobuf enum produce what typegen refuses; a plain struct uses
// none of them.
package schemagen

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	invopop "github.com/invopop/jsonschema"

	jsonschema "github.com/schemastud/go-json-schema"
)

// Generate returns the schema of v's type, with the $id id: an absolute URI
// with no fragment. The bytes are indented by two spaces, end in a newline and
// are the same on every run. The schema is loaded and compiled in a registry
// of its own before it is returned, so a schema Generate returns loads.
func Generate(v any, id string) ([]byte, error) {
	if v == nil {
		return nil, errors.New("schemagen: no value to reflect")
	}
	names := map[string]reflect.Type{}
	var clash error
	r := &invopop.Reflector{
		Anonymous:      true,
		ExpandedStruct: true,
		Namer: func(t reflect.Type) string {
			n := t.Name()
			if n == "" {
				return n
			}
			if prev, ok := names[n]; ok && prev != t && clash == nil {
				clash = fmt.Errorf("schemagen: two types are both $defs/%s: %s and %s", n, typeName(prev), typeName(t))
			}
			names[n] = t
			return n
		},
	}
	s := r.Reflect(v)
	if clash != nil {
		return nil, clash
	}
	s.ID = invopop.ID(id)
	if t := reflect.TypeOf(v); s.Title == "" && t.Name() != "" {
		s.Title = t.Name() // what typegen names the root's type
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("schemagen: %w", err)
	}
	b = append(b, '\n')

	reg := jsonschema.NewRegistry()
	if err := reg.Add(b); err != nil {
		return nil, fmt.Errorf("schemagen: the schema of %s: %w", typeName(reflect.TypeOf(v)), err)
	}
	if _, err := reg.Schema(id); err != nil {
		return nil, fmt.Errorf("schemagen: the schema of %s: %w", typeName(reflect.TypeOf(v)), err)
	}
	return b, nil
}

func typeName(t reflect.Type) string {
	if t.PkgPath() == "" {
		return t.String()
	}
	return t.PkgPath() + "." + t.Name()
}

// Entry is one schema file: File, relative to the directory, holds the schema
// of Value's type with the $id ID.
type Entry struct {
	File  string
	ID    string
	Value any
}

// Write generates each entry and writes its file, making directories as
// needed. It generates every entry before writing any, so an entry that fails
// leaves the directory as it was.
func Write(dir string, entries ...Entry) error {
	out, err := generateAll(entries)
	if err != nil {
		return err
	}
	for i, e := range entries {
		path := filepath.Join(dir, e.File)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, out[i], 0o644); err != nil {
			return err
		}
	}
	return nil
}

// Check generates each entry and compares it with its file, writing nothing.
// It returns an error naming every file that is missing or differs, and nil
// when all match.
func Check(dir string, entries ...Entry) error {
	out, err := generateAll(entries)
	if err != nil {
		return err
	}
	var errs []error
	for i, e := range entries {
		have, err := os.ReadFile(filepath.Join(dir, e.File))
		switch {
		case errors.Is(err, os.ErrNotExist):
			errs = append(errs, fmt.Errorf("%s: missing", e.File))
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", e.File, err))
		case !bytes.Equal(have, out[i]):
			errs = append(errs, fmt.Errorf("%s: differs from its type's schema", e.File))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("schemagen: %d schema file(s) out of date; write them again:\n%w", len(errs), errors.Join(errs...))
	}
	return nil
}

func generateAll(entries []Entry) ([][]byte, error) {
	if len(entries) == 0 {
		return nil, errors.New("schemagen: no entries")
	}
	var files []string
	out := make([][]byte, len(entries))
	for i, e := range entries {
		if e.File == "" || !filepath.IsLocal(e.File) {
			return nil, fmt.Errorf("schemagen: entry %d: %q is not a file inside the directory", i, e.File)
		}
		clean := filepath.Clean(e.File)
		if slices.Contains(files, clean) {
			return nil, fmt.Errorf("schemagen: %s is named by two entries", e.File)
		}
		files = append(files, clean)
		b, err := Generate(e.Value, e.ID)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.File, err)
		}
		out[i] = b
	}
	return out, nil
}
