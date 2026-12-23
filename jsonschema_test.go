package jsonschema_test

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	jsonschema "github.com/schemastud/go-json-schema"
)

//go:embed testdata/schemas/*.json
var embedded embed.FS

const recordID = "https://example.test/schema/record.json"

// sources gives the same folder through embed.FS and os.DirFS.
func sources() map[string]fs.FS {
	return map[string]fs.FS{
		"embed": embedded,
		"dirfs": os.DirFS("."),
	}
}

func loaded(t *testing.T, fsys fs.FS) *jsonschema.Registry {
	t.Helper()
	r := jsonschema.NewRegistry()
	if err := r.AddFS(fsys, "testdata/schemas/*.json"); err != nil {
		t.Fatalf("AddFS: %v", err)
	}
	return r
}

func schema(t *testing.T, r *jsonschema.Registry, ref string) *jsonschema.Schema {
	t.Helper()
	s, err := r.Schema(ref)
	if err != nil {
		t.Fatalf("Schema(%q): %v", ref, err)
	}
	return s
}

func failures(t *testing.T, err error) []jsonschema.Error {
	t.Helper()
	if err == nil {
		t.Fatal("valid, want a validation error")
	}
	var verr *jsonschema.ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("got %T (%v), want *ValidationError", err, err)
	}
	return verr.Errors
}

// one asserts exactly one failure, at pointer with keyword.
func one(t *testing.T, err error, pointer, keyword string) jsonschema.Error {
	t.Helper()
	fs := failures(t, err)
	if len(fs) != 1 {
		t.Fatalf("got %d errors, want 1: %v", len(fs), err)
	}
	if fs[0].Pointer != pointer || fs[0].Keyword != keyword {
		t.Fatalf("got %q %s, want %q %s (%s)", fs[0].Pointer, fs[0].Keyword, pointer, keyword, fs[0].Message)
	}
	return fs[0]
}

const validRecord = `{"id": 1, "name": "abc", "created": "2026-12-23T10:00:00Z",
	"status": "open", "lines": [{"qty": 1}], "a/b": ["x"],
	"inbound": {"kind": "reading", "at": "2026-12-23T10:00:00+01:00"}}`

func TestValidateEachKeyword(t *testing.T) {
	for name, fsys := range sources() {
		t.Run(name, func(t *testing.T) {
			s := schema(t, loaded(t, fsys), recordID)
			if err := s.Validate([]byte(validRecord)); err != nil {
				t.Fatalf("valid record refused: %v", err)
			}
			base := `"id": 1, "name": "abc", "created": "2026-12-23T10:00:00Z"`
			cases := []struct {
				name, doc, pointer, keyword string
			}{
				{"type", `{"id": "1", "name": "abc", "created": "2026-12-23T10:00:00Z"}`, "/id", "type"},
				{"required", `{"id": 1, "created": "2026-12-23T10:00:00Z"}`, "", "required"},
				{"enum", `{` + base + `, "status": "shut"}`, "/status", "enum"},
				{"minimum", `{"id": 0, "name": "abc", "created": "2026-12-23T10:00:00Z"}`, "/id", "minimum"},
				{"maxLength", `{"id": 1, "name": "abcdef", "created": "2026-12-23T10:00:00Z"}`, "/name", "maxLength"},
				{"additionalProperties", `{` + base + `, "extra": true}`, "", "additionalProperties"},
				{"format date-time", `{"id": 1, "name": "abc", "created": "23/12/2026 10:00"}`, "/created", "format"},
				{"format date-time without offset", `{"id": 1, "name": "abc", "created": "2026-12-23T10:00:00"}`, "/created", "format"},
				{"nested array item", `{` + base + `, "lines": [{"qty": 1}, {"qty": -1}]}`, "/lines/1/qty", "minimum"},
				{"required in an array item", `{` + base + `, "lines": [{}]}`, "/lines/0", "required"},
				{"escaped pointer", `{` + base + `, "a/b": ["x", 2]}`, "/a~1b/1", "type"},
			}
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					one(t, s.Validate([]byte(c.doc)), c.pointer, c.keyword)
				})
			}
		})
	}
}

func TestRequiredNamesTheMissingProperty(t *testing.T) {
	s := schema(t, loaded(t, embedded), recordID)
	f := one(t, s.Validate([]byte(`{"id": 1, "created": "2026-12-23T10:00:00Z"}`)), "", "required")
	if !strings.Contains(f.Message, "name") {
		t.Fatalf("message %q does not name the missing property", f.Message)
	}
}

func TestErrorsAreLeavesInAFixedOrder(t *testing.T) {
	s := schema(t, loaded(t, embedded), recordID)
	doc := `{"name": 5, "status": "shut", "created": "nope", "lines": [{"qty": "x"}], "zz": 1}`
	got := failures(t, s.Validate([]byte(doc)))
	want := [][2]string{
		{"", "additionalProperties"},
		{"", "required"},
		{"/created", "format"},
		{"/lines/0/qty", "type"},
		{"/name", "type"},
		{"/status", "enum"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d errors, want %d:\n%v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Pointer != w[0] || got[i].Keyword != w[1] {
			t.Fatalf("error %d: got %q %s, want %q %s\nall: %v", i, got[i].Pointer, got[i].Keyword, w[0], w[1], got)
		}
	}
	for i := 0; i < 20; i++ {
		again := failures(t, s.Validate([]byte(doc)))
		if fmt.Sprint(again) != fmt.Sprint(got) {
			t.Fatalf("order changed between runs:\n%v\n%v", got, again)
		}
	}
}

func TestDefsFragment(t *testing.T) {
	for name, fsys := range sources() {
		t.Run(name, func(t *testing.T) {
			r := loaded(t, fsys)
			s := schema(t, r, recordID+"#/$defs/Inbound")
			if s.Ref() != recordID+"#/$defs/Inbound" {
				t.Fatalf("Ref() = %q", s.Ref())
			}
			if err := s.Validate([]byte(`{"kind": "event", "at": "2026-12-23T10:00:00Z"}`)); err != nil {
				t.Fatalf("valid Inbound refused: %v", err)
			}
			// A $ref inside the fragment, to a sibling $defs entry.
			one(t, s.Validate([]byte(`{"kind": "other", "at": "2026-12-23T10:00:00Z"}`)), "/kind", "enum")
			// A $ref between two registered schemas, with formats asserted there too.
			one(t, s.Validate([]byte(`{"kind": "event", "at": "yesterday"}`)), "/at", "format")
			// The same fragment through the whole schema's $ref.
			one(t, schema(t, r, recordID).Validate([]byte(
				`{"id": 1, "name": "abc", "created": "2026-12-23T10:00:00Z", "inbound": {"kind": "event", "at": 3}}`)),
				"/inbound/at", "type")
			// A percent-encoded fragment names the same schema, compiled once.
			if again := schema(t, r, recordID+"#/%24defs/Inbound"); again != s {
				t.Fatal("an encoded fragment compiled a second schema")
			}
		})
	}
}

func TestSchemaIsCompiledOnce(t *testing.T) {
	r := loaded(t, embedded)
	if schema(t, r, recordID) != schema(t, r, recordID) {
		t.Fatal("the second Schema call compiled again")
	}
}

func TestUnknownRefs(t *testing.T) {
	r := loaded(t, embedded)
	for _, ref := range []string{
		"https://example.test/schema/missing.json",
		recordID + "#/$defs/Missing",
		recordID + "#Inbound",
	} {
		if _, err := r.Schema(ref); err == nil {
			t.Errorf("Schema(%q) succeeded, want an error", ref)
		}
	}
}

func TestRefusedDocuments(t *testing.T) {
	cases := []struct{ file, want string }{
		{"no-id.json", "no top-level $id"},
		{"relative-id.json", "not an absolute URI"},
		{"not-json.json", "not JSON"},
		{"draft-07.json", "not draft 2020-12"},
		{"duplicate.json", "duplicate $id"},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			r := loaded(t, embedded)
			err := r.AddFS(os.DirFS("testdata/refused"), c.file)
			if err == nil {
				t.Fatal("added, want refused")
			}
			if !strings.Contains(err.Error(), c.file) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q should name %s and say %q", err, c.file, c.want)
			}
		})
	}
	t.Run("a batch with one refused adds none", func(t *testing.T) {
		r := jsonschema.NewRegistry()
		dir := t.TempDir()
		write(t, dir, "a.json", `{"$id": "https://example.test/a.json"}`)
		write(t, dir, "b.json", `{"type": "object"}`)
		if err := r.AddFS(os.DirFS(dir), "*.json"); err == nil {
			t.Fatal("added, want refused")
		}
		if _, err := r.Schema("https://example.test/a.json"); err == nil {
			t.Fatal("a.json was added from a refused batch")
		}
	})
	t.Run("duplicate within one batch", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "a.json", `{"$id": "https://example.test/same.json"}`)
		write(t, dir, "b.json", `{"$id": "https://example.test/same.json"}`)
		err := jsonschema.NewRegistry().AddFS(os.DirFS(dir), "*.json")
		if err == nil || !strings.Contains(err.Error(), "duplicate $id") {
			t.Fatalf("got %v, want a duplicate $id error", err)
		}
	})
	t.Run("Add bytes", func(t *testing.T) {
		r := jsonschema.NewRegistry()
		for _, doc := range []string{`{}`, `[]`, `{"$id": 7}`, `{"$id": "https://example.test/f.json#frag"}`, `{"$id": "https://example.test/x.json", "$schema": 1}`} {
			if err := r.Add([]byte(doc)); err == nil {
				t.Errorf("Add(%s) succeeded, want refused", doc)
			}
		}
		// A missing $schema reads as 2020-12, and so does the URI with a trailing "#".
		for _, doc := range []string{
			`{"$id": "https://example.test/plain.json", "type": "string"}`,
			`{"$id": "https://example.test/hash.json", "$schema": "https://json-schema.org/draft/2020-12/schema#"}`,
		} {
			if err := r.Add([]byte(doc)); err != nil {
				t.Errorf("Add(%s): %v", doc, err)
			}
		}
		one(t, schema(t, r, "https://example.test/plain.json").Validate([]byte(`1`)), "", "type")
	})
	t.Run("a pattern matching nothing", func(t *testing.T) {
		if err := jsonschema.NewRegistry().AddFS(embedded, "testdata/nothing/*.json"); err == nil {
			t.Fatal("no error for a pattern matching no file")
		}
	})
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestExternalRefsAreNotFetched serves a schema that would make the instance
// valid, from a server and from a file on disk, and refers to it. The server's
// handler is the loader that fails the test when called; the file is a real
// one that a file loader would read.
func TestExternalRefsAreNotFetched(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		t.Errorf("fetched %s over the network", req.URL)
		w.Write([]byte(`{"type": "string"}`))
	}))
	defer srv.Close()

	abs, err := filepath.Abs("testdata/schemas/common.json")
	if err != nil {
		t.Fatal(err)
	}
	refs := map[string]string{
		"http":     srv.URL + "/string.json",
		"https":    strings.Replace(srv.URL, "http://", "https://", 1) + "/string.json",
		"file url": "file://" + filepath.ToSlash(abs),
		"relative": "common.json",
		"path":     filepath.ToSlash(abs),
	}
	for name, ref := range refs {
		t.Run(name, func(t *testing.T) {
			r := jsonschema.NewRegistry()
			id := "https://example.test/ext/" + strings.ReplaceAll(name, " ", "-") + ".json"
			doc, _ := json.Marshal(map[string]any{"$id": id, "$ref": ref})
			if err := r.Add(doc); err != nil {
				t.Fatalf("Add: %v", err)
			}
			_, err := r.Schema(id)
			if err == nil {
				t.Fatal("compiled, want the external $ref refused")
			}
			named := ref
			if name == "relative" {
				named = "https://example.test/ext/common.json"
			}
			if name == "path" {
				named = "https://example.test" + filepath.ToSlash(abs)
			}
			if !strings.Contains(err.Error(), named) {
				t.Fatalf("error %q does not name the reference %s", err, named)
			}
		})
	}
}

func TestBytes(t *testing.T) {
	r := loaded(t, embedded)
	s := schema(t, r, recordID)
	for name, doc := range map[string]string{
		"invalid JSON":  `{"id": 1,`,
		"trailing data": `{"id": 1, "name": "abc", "created": "2026-12-23T10:00:00Z"} {}`,
		"two values":    `1 2`,
		"empty":         ``,
	} {
		t.Run(name, func(t *testing.T) {
			f := one(t, s.Validate([]byte(doc)), "", "json")
			if f.Message == "" {
				t.Fatal("no message")
			}
		})
	}
	t.Run("trailing whitespace is fine", func(t *testing.T) {
		if err := s.Validate([]byte(`{"id": 1, "name": "abc", "created": "2026-12-23T10:00:00Z"}` + "\n\t ")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a large integer is kept exact", func(t *testing.T) {
		// maximum is 2^53. As a float64, 2^53+1 rounds to 2^53 and would pass.
		ok := `{"id": 9007199254740992, "name": "abc", "created": "2026-12-23T10:00:00Z"}`
		over := `{"id": 9007199254740993, "name": "abc", "created": "2026-12-23T10:00:00Z"}`
		if err := s.Validate([]byte(ok)); err != nil {
			t.Fatalf("2^53 refused: %v", err)
		}
		one(t, s.Validate([]byte(over)), "/id", "maximum")
	})
}

func TestValidationErrorShape(t *testing.T) {
	s := schema(t, loaded(t, embedded), recordID)
	err := s.Validate([]byte(`{"id": 0, "name": "abc", "a/b": [1]}`))
	failures(t, err)
	b, jerr := json.Marshal(err)
	if jerr != nil {
		t.Fatal(jerr)
	}
	const golden = `{"errors":[` +
		`{"pointer":"","keyword":"required","message":"missing property 'created'","properties":["created"]},` +
		`{"pointer":"/a~1b/0","keyword":"type","message":"got number, want string"},` +
		`{"pointer":"/id","keyword":"minimum","message":"minimum: got 0, want 1"}]}`
	if string(b) != golden {
		t.Fatalf("JSON:\n got %s\nwant %s", b, golden)
	}
	const lines = `"" required: missing property 'created'` + "\n" +
		`"/a~1b/0" type: got number, want string` + "\n" +
		`"/id" minimum: minimum: got 0, want 1`
	if err.Error() != lines {
		t.Fatalf("Error():\n got %q\nwant %q", err.Error(), lines)
	}
}

func TestConcurrentUse(t *testing.T) {
	r := loaded(t, embedded)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Schema and Add run alongside Validate.
			if err := r.Add([]byte(fmt.Sprintf(`{"$id": "https://example.test/c/%d.json", "type": "integer"}`, i))); err != nil {
				t.Error(err)
				return
			}
			s, err := r.Schema(recordID + "#/$defs/Inbound")
			if err != nil {
				t.Error(err)
				return
			}
			for j := 0; j < 50; j++ {
				if err := s.Validate([]byte(`{"kind": "event", "at": "2026-12-23T10:00:00Z"}`)); err != nil {
					t.Error(err)
				}
				err := s.Validate([]byte(`{"kind": "x"}`))
				var verr *jsonschema.ValidationError
				if !errors.As(err, &verr) || len(verr.Errors) != 2 {
					t.Errorf("got %v, want two errors", err)
				}
			}
			c, err := r.Schema(fmt.Sprintf("https://example.test/c/%d.json", i))
			if err != nil {
				t.Error(err)
				return
			}
			if c.Validate([]byte(`"x"`)) == nil {
				t.Error("a string passed an integer schema")
			}
		}(i)
	}
	wg.Wait()
}

const propertiesID = "https://example.test/schema/properties.json"

func TestPropertiesAsData(t *testing.T) {
	r := loaded(t, embedded)
	cases := []struct {
		def, doc, pointer, keyword string
		want                       []string
	}{
		{"Required", `{}`, "", "required", []string{"a", "b"}},
		{"Additional", `{"ok": 1, "zz": 1, "yy": 2}`, "", "additionalProperties", []string{"yy", "zz"}},
		{"Dependent", `{"card": "4242"}`, "", "dependentRequired", []string{"cvc", "zip"}},
		{"Nested", `{"owner": {}}`, "/owner", "required", []string{"email", "name"}},
	}
	for _, c := range cases {
		t.Run(c.def, func(t *testing.T) {
			s := schema(t, r, propertiesID+"#/$defs/"+c.def)
			f := one(t, s.Validate([]byte(c.doc)), c.pointer, c.keyword)
			if !slices.Equal(f.Properties, c.want) {
				t.Fatalf("Properties = %q, want %q", f.Properties, c.want)
			}
		})
	}
	t.Run("dependentRequired names only the missing dependents", func(t *testing.T) {
		s := schema(t, r, propertiesID+"#/$defs/Dependent")
		f := one(t, s.Validate([]byte(`{"card": "4242", "zip": "10001"}`)), "", "dependentRequired")
		if !slices.Equal(f.Properties, []string{"cvc"}) {
			t.Fatalf("Properties = %q, want [cvc]", f.Properties)
		}
	})
	t.Run("two failures at one pointer and keyword keep a fixed order", func(t *testing.T) {
		// The library's messages name the properties, so two failures that
		// tie on pointer and keyword differ in message before properties.
		s := schema(t, r, propertiesID+"#/$defs/Tie")
		for i := 0; i < 20; i++ {
			got := failures(t, s.Validate([]byte(`{}`)))
			if len(got) != 2 || !slices.Equal(got[0].Properties, []string{"a"}) || !slices.Equal(got[1].Properties, []string{"b"}) {
				t.Fatalf("got %v, want the failure for a, then for b", got)
			}
		}
	})
	t.Run("a kind with no names has no properties member", func(t *testing.T) {
		err := schema(t, r, recordID).Validate([]byte(`{"id": "1", "name": "abc", "created": "2026-12-23T10:00:00Z"}`))
		f := one(t, err, "/id", "type")
		if f.Properties != nil {
			t.Fatalf("Properties = %q, want nil", f.Properties)
		}
		b, _ := json.Marshal(err)
		if want := `{"errors":[{"pointer":"/id","keyword":"type","message":"got string, want integer"}]}`; string(b) != want {
			t.Fatalf("JSON:\n got %s\nwant %s", b, want)
		}
	})
}

func TestDocument(t *testing.T) {
	reg := jsonschema.NewRegistry()
	b, err := os.ReadFile("testdata/schemas/common.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(b); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"https://example.test/schema/common.json", "https://example.test/schema/common.json#"} {
		got, ok := reg.Document(id)
		if !ok || !bytes.Equal(got, b) {
			t.Errorf("Document(%q) = %d bytes, %v; want the bytes added", id, len(got), ok)
		}
		got[0] = 'x' // a copy: the registry's bytes stay as added
	}
	if again, _ := reg.Document("https://example.test/schema/common.json"); !bytes.Equal(again, b) {
		t.Error("changing a returned document changed the registry's")
	}
	if _, ok := reg.Document("https://example.test/schema/nowhere.json"); ok {
		t.Error("Document found a document that was never added")
	}
}
