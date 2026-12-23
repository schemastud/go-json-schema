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

## Releases

No release is tagged yet: release tags wait on the owner's ruling. Until then, pin a commit; Go resolves it to a
pseudo-version:

```
go get github.com/schemastud/go-json-schema@<commit>
```

## License

MIT
