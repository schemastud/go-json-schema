# go-json-schema

Framework-free JSON Schema toolkit for Go: a registry by `$id`, validation with JSON-pointer errors, schema-to-Go
types and Go-to-schema generation.

```
go get github.com/schemastud/go-json-schema
```

Package `jsonschema` keeps draft 2020-12 schemas in a registry keyed by their `$id` and validates JSON bytes against
them. It wraps [`santhosh-tekuri/jsonschema/v6`](https://github.com/santhosh-tekuri/jsonschema) and adds no validator
of its own. What it adds:

- **A closed registry.** A `$ref` resolves against the schema's `$id` and only to schemas in the registry. A `$ref` to
  anything else (an `http(s)://` URL, a `file://` URL, a path) fails when the schema is compiled, naming the
  reference. Nothing is fetched over the network or read from disk.
- **Formats asserted.** The validator leaves `format` as an annotation by default for draft 2020-12. Here it is an
  assertion, so `"format": "date-time"` refuses anything that is not RFC 3339.
- **Errors as data.** A failure is a list of errors, each with an RFC 6901 pointer into the instance, the failing
  keyword and the library's message, in a fixed order, ready to answer as a 422.

## Loading and validating

```go
package emit

import (
	"embed"
	"encoding/json"
	"errors"
	"net/http"

	jsonschema "github.com/schemastud/go-json-schema"
)

//go:embed schemas/*.json
var schemaFiles embed.FS

var registry = func() *jsonschema.Registry {
	r := jsonschema.NewRegistry()
	if err := r.AddFS(schemaFiles, "schemas/*.json"); err != nil {
		panic(err) // names the file: no $id, a duplicate $id, not JSON, or not draft 2020-12
	}
	return r
}()

func handle(w http.ResponseWriter, body []byte) {
	// A $id, or a $id with a JSON-pointer fragment naming one of its $defs.
	inbound, err := registry.Schema("https://whiffletree.ai/schema/emit/1.json#/$defs/Inbound")
	if err != nil {
		panic(err) // unknown $id or fragment, or a $ref outside the registry
	}

	err = inbound.Validate(body)
	var verr *jsonschema.ValidationError
	if errors.As(err, &verr) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		json.NewEncoder(w).Encode(verr)
		return
	}
	// ... the body is valid
}
```

`AddFS` takes any `fs.FS`, so `os.DirFS("schemas")` works the same way; `Add` takes one document's bytes. Each schema
is compiled on first use and cached. A `Registry` is safe for concurrent use, `Add` alongside `Schema` included, and a
`*Schema` is immutable.

## Reading the errors

`Validate` returns `nil` or a `*ValidationError`. It marshals as:

```json
{"errors":[
  {"pointer":"","keyword":"required","message":"missing property 'created'","properties":["created"]},
  {"pointer":"/a~1b/0","keyword":"type","message":"got number, want string"},
  {"pointer":"/id","keyword":"minimum","message":"minimum: got 0, want 1"}
]}
```

and its `Error()` gives one line per error: `"/id" minimum: minimum: got 0, want 1`.

- `pointer` is the instance location: `""` for the root, each token escaped (`~` as `~0`, `/` as `~1`), so index 0 of
  the key `a/b` is `/a~1b/0`.
- `properties` names, sorted, the properties a `required`, `additionalProperties` or `dependentRequired` failure is
  about: the missing ones, the ones not allowed, the missing dependents. Every other failure leaves it out of the JSON.
  To reach a property itself, join `pointer` with each name escaped as an RFC 6901 token: `created` at `""` is
  `/created`, and `a/b` at `/owner` is `/owner/a~1b`.
- Only the leaf failures are listed, never the wrapping nodes (`allOf`, `$ref`, the schema itself).
- The order is fixed: by pointer, then keyword (then message, then properties, should two match).
- Bytes that are not one JSON value, trailing data included, are one error at pointer `""` with keyword `json`.
  Numbers are decoded exactly, so `9007199254740993` is not rounded to `2^53` at a `maximum`.

**A `required` failure points at the object, not at the missing property**, and its message names the property
(`missing property 'created'`; several, `missing properties 'a', 'b'`). The property is not in the instance, so a
pointer to it would locate nothing there; the object is where the `required` keyword applied and failed. This is the
wrapped library's instance location and the `instanceLocation` of the JSON Schema output formats, so the pointer
agrees with every other tool reading the same failure. A consumer that wants a per-field answer reads the names from
`properties`: it joins the pointer and each name, as above.

## Go types from a schema

Package `typegen` and the command `schemas` write Go types from schemas in a registry, so a type and the schema that
checks its bytes cannot drift apart:

```
go run github.com/schemastud/go-json-schema/cmd/schemas types \
  --ref 'https://example.test/schema/feed.json#/$defs/Message' \
  --ref 'https://example.test/schema/feed.json#/$defs/Log' \
  --package feed --out feed/feed.go schemas/
```

It loads the named files, and every `*.json` under a named folder, into one registry, and writes gofmt'd source with
a header naming each ref and the sha256 of each document it read. The same bytes give the same file. In Go,
`typegen.Generate(reg, "feed", refs...)` returns the same source. It reads the documents' own bytes (through
`Registry.Document`), so struct fields follow the schema's property order; each ref is compiled through the registry
first, so a schema that would not validate generates nothing.

The mapping:

- **Names.** Every `$defs` entry the refs reach is one named type, named from its key, and a `$ref` is that type. An
  inline object, enum, const or array item is named from its parent and property (`Notice.notice` is `NoticeNotice`).
  A name is the key's runs of letters and digits, each capitalized, so `needs_input` is `NeedsInput` and `id` is `Id`.
  The whole document, as a ref with no fragment, is named by its `title`.
- **Objects** are structs, their fields in the schema's order, tagged `json:"<name>"`. A required property is a value;
  an optional one has `omitempty` and is a pointer if it is a scalar or a struct, a nil slice or map otherwise.
  `additionalProperties: false` adds nothing, since validation refuses an unknown member. An object with no
  `properties` and an `additionalProperties` schema is `map[string]T`.
- **Scalars.** `string` is `string`, `integer` `int64`, `number` `float64`, `boolean` `bool`. `format: date-time`
  stays a `string`, with a doc comment, so a value re-encodes byte for byte; parse it when you need a time. A
  `$defs` entry that is a scalar or an array is a named type of it (`type Count int64`, `type Log []Message`).
- **`enum` and `const`** of strings are a named string type with one constant per value. A constant is
  `<Type><Value>` when the value is a word of letters, digits, `_` and `-` (`NoticeNoticeWhatOverdue`), and
  `<Type>Value` otherwise (a `const` that is a URL is `VersionValue`).
- **A discriminated `oneOf`** is a union struct. Its variants, `$ref`s or inline objects, must share a property that
  is a different string `const` in each; the first such property in the first variant's order is the discriminator.
  The struct has one pointer field per variant, named from the variant's const value; an inline variant's type is
  `<Union><Const>` (`LabelPlain`). `UnmarshalJSON` reads the discriminator and decodes into that variant, and refuses
  a missing or unknown value; `MarshalJSON` writes the one variant set and refuses none or several.
- **`description`** is the doc comment.

Anything else fails, naming the schema's location (`<$id>#<pointer>`): any other `oneOf`, an `anyOf` or `allOf`, a
`type` list, a schema with no `type`, a `const` or `enum` that is not of strings, and an `additionalProperties` schema
beside `properties`. The generator never writes `any`. Keywords that only constrain (`pattern`, `minimum`,
`maxLength` and the rest) add nothing to the types: validate the bytes, then decode them.

## Schemas from Go types

Package `schemagen` writes a draft 2020-12 schema from a Go type, for an API whose structs are the source. It reflects
with [`invopop/jsonschema`](https://github.com/invopop/jsonschema) (v0.14.0). A program sees only the types compiled
into it, so there is no `schemas` subcommand: your own command lists your types and calls `Write`, and CI calls
`Check`, which writes nothing and fails naming each file that is missing or differs. invopop and what it requires
are in your module graph, but Go's graph pruning means a program that imports only `jsonschema` (or `typegen`) never
compiles them.

```go
// cmd/schemas-generate/main.go in your module
func main() {
	entries := []schemagen.Entry{
		{File: "account.json", ID: "https://api.example.com/schema/account.json", Value: api.Account{}},
		{File: "invoice.json", ID: "https://api.example.com/schema/invoice.json", Value: api.Invoice{}},
	}
	do := schemagen.Write
	if len(os.Args) > 1 && os.Args[1] == "--check" {
		do = schemagen.Check
	}
	if err := do("schema", entries...); err != nil {
		log.Fatal(err)
	}
}
```

`Generate(v, id)` returns one schema: the root is `v`'s type itself (not a `$ref` to it), with the `$id` you give and
`$schema` 2020-12; a relative `$id` or one with a fragment is refused, as the registry refuses it. The bytes are
indented by two spaces, end in a newline and are the same on every run, and each schema is loaded and compiled in a
registry before it is returned. `Write` generates every entry before it writes any.

The reflector's settings, chosen so that `typegen` can type the result:

| Setting | Value | So that |
| --- | --- | --- |
| `ExpandedStruct` | `true` | the root is the type itself, and its `$id` validates a value directly |
| `Anonymous` | `true` | `$defs` entries carry no `$id` of their own; the root's is the one given |
| `DoNotReference` | `false` | every named struct reached is a `$defs` entry, named by its Go name, and a `$ref` to it; two types of one name are refused |
| `AllowAdditionalProperties` | `false` | every struct is `additionalProperties: false` |
| `RequiredFromJSONSchemaTags` | `false` | a field is required unless its `json` tag says `omitempty`; a pointer adds no `null` |
| `CommentMap` | not set | doc comments are not read; `description` comes from the `jsonschema` tag |
| root `title` | the Go type's name | `typegen` names a whole document by its title |

Fields are named by their `json` tags (`json:"-"` and unexported fields are left out). The `jsonschema` tag gives
`description`, `example`, `format`, `enum`, `pattern` and bounds (`minimum`, `maxLength`, `minItems`, …).
`time.Time` is a `string` with `format: date-time`, a map is an object with an `additionalProperties` schema, and a
slice is an array. A method such as Laravel for Go's `Rules()` is not read.

What `typegen` will refuse, so keep it out of these types: the `jsonschema` tag's `nullable`, `oneof_*` and
`anyof_*`, an interface field (`any`), and a protobuf enum.

## Releases

No release is tagged yet: release tags wait on the owner's ruling. Until then, pin a commit; Go resolves it to a
pseudo-version:

```
go get github.com/schemastud/go-json-schema@<commit>
```

## License

MIT
