// Package jsonschema keeps JSON Schemas (draft 2020-12) in a registry keyed by
// their canonical $id and validates JSON bytes against them, reporting each
// failure as data: an RFC 6901 pointer into the instance, the failing keyword
// and a message.
//
// It wraps github.com/santhosh-tekuri/jsonschema/v6 and adds no validation of
// its own. What it adds is the registry, a closed world for $ref (nothing is
// fetched over the network or read from disk outside the registry), format
// assertions turned on, and errors shaped for an API answer.
package jsonschema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"strings"
	"sync"

	lib "github.com/santhosh-tekuri/jsonschema/v6"
)

// draft2020 is the only $schema a registered document may declare. A document
// without $schema is read as draft 2020-12.
const draft2020 = "https://json-schema.org/draft/2020-12/schema"

// Registry holds schemas by their top-level $id and compiles each on first use.
//
// A Registry is safe for concurrent use. Add and AddFS may run concurrently with
// Schema and with each other: every call holds the registry's lock while it
// changes or reads the set of documents, so a Schema call sees each document
// either wholly added or not at all. A *Schema already returned is immutable
// and is not affected by later additions.
type Registry struct {
	mu       sync.RWMutex
	compiler *lib.Compiler
	ids      map[string]string  // $id -> where it came from, for duplicate errors
	raw      map[string][]byte  // $id -> the document's bytes as added
	compiled map[string]*Schema // canonical ref -> compiled schema
}

// NewRegistry returns an empty registry. Its compiler asserts formats, reads a
// document without $schema as draft 2020-12, and resolves a $ref only to a
// schema in the registry (or to the draft's own metaschemas, which the wrapped
// library embeds).
func NewRegistry() *Registry {
	c := lib.NewCompiler()
	c.DefaultDraft(lib.Draft2020)
	c.AssertFormat()
	c.UseLoader(refusingLoader{})
	return &Registry{
		compiler: c,
		ids:      map[string]string{},
		raw:      map[string][]byte{},
		compiled: map[string]*Schema{},
	}
}

// refusingLoader is the compiler's only loader. The compiler consults it for
// any URL that is neither registered nor a metaschema, and it refuses every one
// without any I/O.
type refusingLoader struct{}

func (refusingLoader) Load(u string) (any, error) {
	return nil, fmt.Errorf("%s is not in the registry, and nothing is fetched", u)
}

// Add registers one schema document. It is refused when it is not JSON, has no
// top-level $id, has an $id that is not an absolute URI, repeats an $id already
// registered, or declares a $schema other than draft 2020-12.
func (r *Registry) Add(b []byte) error {
	d, err := parseDocument("document", b)
	if err != nil {
		return err
	}
	return r.addAll([]*document{d})
}

// AddFS registers every file of fsys matching one of the patterns (fs.Glob
// syntax, such as "schemas/*.json"). It works with an embed.FS and with
// os.DirFS. The files are checked before any is added: when one is refused,
// none is added, and the error names the file. A pattern matching no file is an
// error, so a misspelt folder does not load an empty registry.
func (r *Registry) AddFS(fsys fs.FS, patterns ...string) error {
	if len(patterns) == 0 {
		return errors.New("jsonschema: AddFS needs at least one pattern")
	}
	var docs []*document
	seen := map[string]bool{}
	for _, p := range patterns {
		names, err := fs.Glob(fsys, p)
		if err != nil {
			return fmt.Errorf("jsonschema: pattern %q: %w", p, err)
		}
		if len(names) == 0 {
			return fmt.Errorf("jsonschema: pattern %q matches no file", p)
		}
		for _, name := range names {
			if seen[name] {
				continue
			}
			seen[name] = true
			b, err := fs.ReadFile(fsys, name)
			if err != nil {
				return fmt.Errorf("jsonschema: %s: %w", name, err)
			}
			d, err := parseDocument(name, b)
			if err != nil {
				return err
			}
			docs = append(docs, d)
		}
	}
	return r.addAll(docs)
}

type document struct {
	source string
	id     string
	doc    any
	raw    []byte
}

func parseDocument(source string, b []byte) (*document, error) {
	doc, err := decode(b)
	if err != nil {
		return nil, fmt.Errorf("jsonschema: %s: not JSON: %w", source, err)
	}
	obj, ok := doc.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("jsonschema: %s: a schema document must be a JSON object", source)
	}
	if s, present := obj["$schema"]; present {
		str, _ := s.(string)
		if strings.TrimSuffix(str, "#") != draft2020 {
			return nil, fmt.Errorf("jsonschema: %s: $schema %v is not draft 2020-12 (%s)", source, jsonText(s), draft2020)
		}
	}
	rawID, present := obj["$id"]
	if !present {
		return nil, fmt.Errorf("jsonschema: %s: no top-level $id", source)
	}
	id, ok := rawID.(string)
	if !ok {
		return nil, fmt.Errorf("jsonschema: %s: $id %v is not a string", source, jsonText(rawID))
	}
	canon, err := canonicalID(id)
	if err != nil {
		return nil, fmt.Errorf("jsonschema: %s: $id %q: %w", source, id, err)
	}
	return &document{source: source, id: canon, doc: doc, raw: bytes.Clone(b)}, nil
}

// canonicalID checks that id is an absolute URI with no fragment (an empty one,
// a trailing "#", is dropped) and returns it as the registry's key.
func canonicalID(id string) (string, error) {
	u, err := url.Parse(id)
	if err != nil {
		return "", err
	}
	if !u.IsAbs() {
		return "", errors.New("not an absolute URI")
	}
	if u.Fragment != "" {
		return "", errors.New("an $id carries no fragment")
	}
	return strings.TrimSuffix(id, "#"), nil
}

func (r *Registry) addAll(docs []*document) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	batch := map[string]string{}
	for _, d := range docs {
		if prev, ok := r.ids[d.id]; ok {
			return fmt.Errorf("jsonschema: %s: duplicate $id %q (already registered from %s)", d.source, d.id, prev)
		}
		if prev, ok := batch[d.id]; ok {
			return fmt.Errorf("jsonschema: %s: duplicate $id %q (also in %s)", d.source, d.id, prev)
		}
		batch[d.id] = d.source
	}
	for _, d := range docs {
		if err := r.compiler.AddResource(d.id, d.doc); err != nil {
			// Only reachable for an $id the compiler already holds by
			// another route, such as a metaschema's URL.
			return fmt.Errorf("jsonschema: %s: %w", d.source, err)
		}
		r.ids[d.id] = d.source
		r.raw[d.id] = d.raw
	}
	return nil
}

// Document returns a copy of the bytes of the document registered under id (a
// $id, without a fragment), and whether there is one. A generator reads it to
// keep what a compiled schema does not, such as the order of properties.
func (r *Registry) Document(id string) ([]byte, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	b, ok := r.raw[strings.TrimSuffix(id, "#")]
	if !ok {
		return nil, false
	}
	return bytes.Clone(b), true
}

// Schema returns the compiled schema for ref: a registered $id, optionally
// followed by a JSON-pointer fragment naming a subschema, such as
// "https://whiffletree.ai/schema/emit/1.json#/$defs/Inbound". Each is compiled
// once and cached. A $ref inside it that names anything outside the registry
// fails here, with an error naming the reference.
func (r *Registry) Schema(ref string) (*Schema, error) {
	id, frag, _ := strings.Cut(ref, "#")
	if frag != "" && !strings.HasPrefix(frag, "/") {
		return nil, fmt.Errorf("jsonschema: %s: the fragment must be a JSON pointer, such as #/$defs/Name", ref)
	}
	if unescaped, err := url.PathUnescape(frag); err == nil {
		frag = unescaped
	}
	key := id
	if frag != "" {
		key = id + "#" + frag
	}

	r.mu.RLock()
	s, ok := r.compiled[key]
	_, known := r.ids[id]
	r.mu.RUnlock()
	if ok {
		return s, nil
	}
	if !known {
		return nil, fmt.Errorf("jsonschema: no schema with $id %q in the registry", id)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.compiled[key]; ok {
		return s, nil
	}
	compiled, err := r.compiler.Compile(id + "#" + encodeFragment(frag))
	if err != nil {
		return nil, fmt.Errorf("jsonschema: %s: %w", key, err)
	}
	s = &Schema{ref: key, compiled: compiled}
	r.compiled[key] = s
	return s, nil
}

// encodeFragment percent-encodes a JSON pointer for use as a URI fragment, the
// form the wrapped compiler reads.
func encodeFragment(ptr string) string {
	if ptr == "" {
		return ""
	}
	toks := strings.Split(ptr[1:], "/")
	for i, t := range toks {
		toks[i] = url.PathEscape(t)
	}
	return "/" + strings.Join(toks, "/")
}

func jsonText(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
