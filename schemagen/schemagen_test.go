package schemagen_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	jsonschema "github.com/schemastud/go-json-schema"
	"github.com/schemastud/go-json-schema/schemagen"
	"github.com/schemastud/go-json-schema/typegen"
)

var update = flag.Bool("update", false, "rewrite testdata/ from the structs")

// The structs the golden schemas are written from.

type Account struct {
	ID        int64            `json:"id" jsonschema:"minimum=1,description=The account's number."`
	Email     string           `json:"email" jsonschema:"format=email,example=ada@example.test"`
	Status    string           `json:"status" jsonschema:"enum=active,enum=closed"`
	Owner     Person           `json:"owner"`
	Members   []Person         `json:"members"`
	Limits    map[string]int64 `json:"limits"`
	Manager   *Person          `json:"manager,omitempty"`
	Note      *string          `json:"note,omitempty" jsonschema:"maxLength=200"`
	Tags      []string         `json:"tags,omitempty"`
	CreatedAt time.Time        `json:"createdAt"`
	internal  string           // not exported, so not in the schema
	Skipped   string           `json:"-"`
}

type Person struct {
	Name    string    `json:"name" jsonschema:"minLength=1,maxLength=80,description=As the person writes it."`
	Since   time.Time `json:"since"`
	Address Address   `json:"address"`
}

type Address struct {
	Lines   []string `json:"lines" jsonschema:"minItems=1,maxItems=4"`
	Country string   `json:"country" jsonschema:"pattern=^[A-Z]{2}$"`
}

type Invoice struct {
	Number  string    `json:"number"`
	Account int64     `json:"account" jsonschema:"minimum=1"`
	Lines   []Line    `json:"lines"`
	Total   float64   `json:"total" jsonschema:"minimum=0"`
	Due     time.Time `json:"due"`
	Paid    bool      `json:"paid,omitempty"`
}

type Line struct {
	What   string  `json:"what"`
	Qty    int     `json:"qty" jsonschema:"minimum=1,maximum=1000"`
	Amount float64 `json:"amount"`
}

const base = "https://example.test/schema/api/"

func entries() []schemagen.Entry {
	return []schemagen.Entry{
		{File: "account.json", ID: base + "account.json", Value: Account{}},
		{File: "invoice.json", ID: base + "invoice.json", Value: Invoice{}},
	}
}

func filled() map[string]any {
	note := "keeps the books"
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	ada := Person{Name: "Ada", Since: at, Address: Address{Lines: []string{"1 Way"}, Country: "GB"}}
	return map[string]any{
		"account.json": Account{
			ID: 7, Email: "ada@example.test", Status: "active", Owner: ada,
			Members: []Person{ada}, Limits: map[string]int64{"seats": 5},
			Manager: &ada, Note: &note, Tags: []string{"pilot"}, CreatedAt: at,
		},
		"invoice.json": Invoice{
			Number: "INV-1", Account: 7, Total: 12.5, Due: at, Paid: true,
			Lines: []Line{{What: "seat", Qty: 5, Amount: 2.5}},
		},
	}
}

// TestGolden writes the schemas and compares them with testdata/.
func TestGolden(t *testing.T) {
	if *update {
		if err := schemagen.Write("testdata", entries()...); err != nil {
			t.Fatal(err)
		}
	}
	if err := schemagen.Check("testdata", entries()...); err != nil {
		t.Fatalf("%v\n(run go test ./schemagen -update and read the diff)", err)
	}
}

func TestDeterministic(t *testing.T) {
	first, err := schemagen.Generate(Account{}, base+"account.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(first, []byte("}\n")) || !bytes.Contains(first, []byte("\n  \"")) {
		t.Errorf("not two-space indented with a final newline:\n%s", first)
	}
	for range 20 {
		again, err := schemagen.Generate(Account{}, base+"account.json")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first, again) {
			t.Fatal("two runs differ")
		}
	}
}

func TestShape(t *testing.T) {
	b, err := os.ReadFile("testdata/account.json")
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Schema     string                     `json:"$schema"`
		ID         string                     `json:"$id"`
		Ref        *string                    `json:"$ref"`
		Type       string                     `json:"type"`
		Required   []string                   `json:"required"`
		Additional *bool                      `json:"additionalProperties"`
		Properties map[string]json.RawMessage `json:"properties"`
		Defs       map[string]json.RawMessage `json:"$defs"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if s.Schema != "https://json-schema.org/draft/2020-12/schema" || s.ID != base+"account.json" {
		t.Errorf("$schema %q, $id %q", s.Schema, s.ID)
	}
	if s.Ref != nil || s.Type != "object" {
		t.Errorf("the root is not the type itself: $ref %v, type %q", s.Ref, s.Type)
	}
	if s.Additional == nil || *s.Additional {
		t.Error("the root is not additionalProperties: false")
	}
	if got := strings.Join(s.Required, ","); got != "id,email,status,owner,members,limits,createdAt" {
		t.Errorf("required %s", got)
	}
	for _, gone := range []string{"internal", "Skipped", "-"} {
		if _, ok := s.Properties[gone]; ok {
			t.Errorf("property %q is in the schema", gone)
		}
	}
	if _, ok := s.Defs["Person"]; !ok {
		t.Errorf("no $defs/Person: %v", s.Defs)
	}
	for _, want := range []string{
		`"$ref": "#/$defs/Person"`,
		`"format": "date-time"`,
		`"description": "The account's number."`,
		`"enum": [`,
		`"minimum": 1`,
		`"examples": [`,
	} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("account.json has no %s", want)
		}
	}
	for _, never := range []string{`"anyOf"`, `"oneOf"`, `"null"`, `"type": [`} {
		if bytes.Contains(b, []byte(never)) {
			t.Errorf("account.json has %s", never)
		}
	}
}

func registry(t *testing.T) *jsonschema.Registry {
	t.Helper()
	reg := jsonschema.NewRegistry()
	if err := reg.AddFS(os.DirFS("testdata"), "*.json"); err != nil {
		t.Fatal(err)
	}
	return reg
}

// TestValidatesItsOwnEncoding: each schema accepts its struct's encoding of a
// filled value, and refuses it with an unknown member added.
func TestValidatesItsOwnEncoding(t *testing.T) {
	reg := registry(t)
	for file, v := range filled() {
		t.Run(file, func(t *testing.T) {
			s, err := reg.Schema(base + file)
			if err != nil {
				t.Fatal(err)
			}
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Validate(b); err != nil {
				t.Fatalf("its own encoding is refused:\n%s\n%v", b, err)
			}
			var m map[string]any
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			m["unknown"] = 1
			extra, _ := json.Marshal(m)
			err = s.Validate(extra)
			var ve *jsonschema.ValidationError
			if !errorsAs(err, &ve) || len(ve.Errors) != 1 || ve.Errors[0].Keyword != "additionalProperties" ||
				len(ve.Errors[0].Properties) != 1 || ve.Errors[0].Properties[0] != "unknown" {
				t.Errorf("an unknown member: %v", err)
			}
		})
	}
	// A nested struct is closed too.
	s, _ := reg.Schema(base + "account.json")
	b, _ := json.Marshal(filled()["account.json"])
	b = bytes.Replace(b, []byte(`"country":"GB"`), []byte(`"country":"GB","zip":"x"`), 1)
	if err := s.Validate(b); err == nil || !strings.Contains(err.Error(), "/owner/address") {
		t.Errorf("an unknown member of a nested struct: %v", err)
	}
}

func errorsAs(err error, target **jsonschema.ValidationError) bool {
	ve, ok := err.(*jsonschema.ValidationError)
	if ok {
		*target = ve
	}
	return ok
}

// TestTyped: 02's typegen types each golden schema.
func TestTyped(t *testing.T) {
	reg := registry(t)
	for _, e := range entries() {
		src, err := typegen.Generate(reg, "api", e.ID)
		if err != nil {
			t.Errorf("%s: %v", e.File, err)
			continue
		}
		if !bytes.Contains(src, []byte("CreatedAt string")) && e.File == "account.json" {
			t.Errorf("account.json typed without CreatedAt string:\n%s", src)
		}
	}
}

func TestCheck(t *testing.T) {
	dir := t.TempDir()
	if err := schemagen.Check(dir, entries()...); err == nil || !strings.Contains(err.Error(), "account.json: missing") {
		t.Errorf("Check on an empty directory: %v", err)
	}
	if err := schemagen.Write(dir, entries()...); err != nil {
		t.Fatal(err)
	}
	if err := schemagen.Check(dir, entries()...); err != nil {
		t.Fatalf("Check after Write: %v", err)
	}
	path := filepath.Join(dir, "invoice.json")
	b, _ := os.ReadFile(path)
	if err := os.WriteFile(path, bytes.Replace(b, []byte(`"minimum": 1`), []byte(`"minimum": 2`), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	err := schemagen.Check(dir, entries()...)
	if err == nil || !strings.Contains(err.Error(), "invoice.json: differs") || strings.Contains(err.Error(), "account.json") {
		t.Errorf("Check after a change to invoice.json: %v", err)
	}
	if got, _ := os.ReadFile(path); bytes.Equal(got, b) {
		t.Error("Check wrote the file")
	}
}

func TestWriteMakesDirectories(t *testing.T) {
	dir := t.TempDir()
	if err := schemagen.Write(dir, schemagen.Entry{File: "v1/line.json", ID: base + "v1/line.json", Value: Line{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "v1", "line.json")); err != nil {
		t.Fatal(err)
	}
}

func TestRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, id, says string
		v              any
	}{
		{"relative id", "account.json", "absolute", Account{}},
		{"fragment id", base + "account.json#/x", "fragment", Account{}},
		{"no value", base + "x.json", "no value", nil},
	} {
		if _, err := schemagen.Generate(tc.v, tc.id); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v, want an error saying %q", tc.name, err, tc.says)
		}
	}

	type Person struct {
		Other string `json:"other"`
	}
	type Both struct {
		A Person         `json:"a"`
		B schemaPersonOf `json:"b"`
	}
	_, err := schemagen.Generate(Both{}, base+"both.json")
	if err == nil || !strings.Contains(err.Error(), "two types are both $defs/Person") {
		t.Errorf("two types named Person: %v", err)
	}

	dir := t.TempDir()
	bad := []schemagen.Entry{
		{File: "ok.json", ID: base + "ok.json", Value: Line{}},
		{File: "bad.json", ID: "bad.json", Value: Line{}},
	}
	if err := schemagen.Write(dir, bad...); err == nil || !strings.Contains(err.Error(), "bad.json") {
		t.Errorf("Write with a bad entry: %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("Write with a bad entry wrote %d file(s)", len(left))
	}
	for _, e := range []schemagen.Entry{
		{File: "../out.json", ID: base + "out.json", Value: Line{}},
		{File: "", ID: base + "out.json", Value: Line{}},
	} {
		if err := schemagen.Write(dir, e); err == nil || !strings.Contains(err.Error(), "not a file inside") {
			t.Errorf("Write %q: %v", e.File, err)
		}
	}
	twice := []schemagen.Entry{
		{File: "a.json", ID: base + "a.json", Value: Line{}},
		{File: "./a.json", ID: base + "b.json", Value: Line{}},
	}
	if err := schemagen.Check(dir, twice...); err == nil || !strings.Contains(err.Error(), "named by two entries") {
		t.Errorf("one file twice: %v", err)
	}
}

// schemaPersonOf is Person under its own name, to make a clash.
type schemaPersonOf = Person
