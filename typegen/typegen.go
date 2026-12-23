// Package typegen writes Go types from a JSON Schema held in a
// jsonschema.Registry.
//
// It walks the registered document's own bytes rather than the compiled
// schema, because the compiled schema keeps properties in a map and the
// generated structs follow the schema's property order. The schema is compiled
// through the registry first, so a schema that does not compile, or that
// refers outside the registry, is refused before anything is generated.
//
// The mapping:
//
//   - Every reachable $defs entry is one named type, named from its key, so a
//     $ref is that named type and never an inlined copy. An inline object, enum,
//     const or union is named from its parent and property (Alert.alert is
//     AlertAlert).
//   - An object with properties is a struct, its fields in the schema's
//     property order and tagged json:"<name>". A required property is a value
//     field. An optional one has omitempty, and is a pointer for scalars and
//     structs, a nil slice or map otherwise. additionalProperties: false adds
//     nothing; an object with no properties and an additionalProperties schema
//     is map[string]T.
//   - string is string, integer int64, number float64, boolean bool. A
//     date-time stays a string, with a doc comment, so a value re-encodes byte
//     for byte.
//   - A string enum is a named string type with one constant per value; a
//     string const is a named type with its one constant. A constant is named
//     <Type><Value> ("overdue" of NoticeWhat is NoticeWhatOverdue) when the value
//     is a word of letters, digits, '_' and '-'; otherwise it is <Type>Value.
//   - A oneOf whose variants ($refs or inline objects) share a property with a
//     different string const in each is a union struct: one pointer field per
//     variant, an UnmarshalJSON that reads that property and decodes into its
//     variant, and a MarshalJSON that writes the one variant set. An inline
//     variant is named <Union><Const>.
//   - description is the doc comment.
//
// Any other oneOf, an anyOf or allOf, a type list, a non-string const or enum,
// and an object with neither properties nor an additionalProperties schema
// fail, naming the schema's location. The generator never writes any.
package typegen

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/format"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	jsonschema "github.com/schemastud/go-json-schema"
)

// Generate writes the Go source, in package pkg, of the types reachable from
// each ref: a registered $id with an optional JSON-pointer fragment, such as
// "https://example.test/schema/feed.json#/$defs/Reading". Several refs share
// one file, so a type two of them reach is declared once. The same registry
// and refs give the same bytes.
func Generate(reg *jsonschema.Registry, pkg string, refs ...string) (src []byte, err error) {
	if !isIdent(pkg) {
		return nil, fmt.Errorf("typegen: %q is not a package name", pkg)
	}
	if len(refs) == 0 {
		return nil, fmt.Errorf("typegen: no ref to generate")
	}
	for _, ref := range refs {
		if _, err := reg.Schema(ref); err != nil {
			return nil, fmt.Errorf("typegen: %w", err)
		}
	}
	g := &gen{
		reg:   reg,
		docs:  map[string]*doc{},
		owner: map[string]string{},
		byLoc: map[string]typ{},
		decls: map[string]string{},
	}
	defer func() {
		if r := recover(); r != nil {
			ge, ok := r.(genError)
			if !ok {
				panic(r)
			}
			src, err = nil, ge
		}
	}()
	for _, ref := range refs {
		id, frag, _ := strings.Cut(ref, "#")
		if unescaped, err := url.PathUnescape(frag); err == nil {
			frag = unescaped
		}
		root := g.locate(g.load(strings.TrimSuffix(id, "#")), frag)
		g.named(root, g.defName(root))
	}
	return g.source(refs, pkg)
}

type genError struct{ msg string }

func (e genError) Error() string { return e.msg }

func (g *gen) fail(l loc, format string, args ...any) {
	panic(genError{fmt.Sprintf("typegen: %s: %s", l, fmt.Sprintf(format, args...))})
}

type doc struct {
	id   string
	root *value
	sum  [sha256.Size]byte
}

// loc is a schema in a document, at a JSON pointer.
type loc struct {
	doc *doc
	ptr string
	v   *value
}

func (l loc) String() string { return l.doc.id + "#" + l.ptr }

func (l loc) child(v *value, tokens ...string) loc {
	p := l.ptr
	for _, t := range tokens {
		p += "/" + escapeToken(t)
	}
	return loc{doc: l.doc, ptr: p, v: v}
}

// typ is a Go type expression and what its underlying type is: 's' a scalar,
// 't' a struct, 'l' a slice, 'm' a map.
type typ struct {
	expr  string
	class byte
}

type gen struct {
	reg   *jsonschema.Registry
	docs  map[string]*doc
	owner map[string]string // Go identifier -> the location that took it
	byLoc map[string]typ    // location -> its named type
	decls map[string]string // type name -> its declarations
	json  bool              // the source needs encoding/json and fmt
}

func (g *gen) load(id string) *doc {
	if d, ok := g.docs[id]; ok {
		return d
	}
	b, ok := g.reg.Document(id)
	if !ok {
		panic(genError{fmt.Sprintf("typegen: no document with $id %q in the registry", id)})
	}
	v, err := parse(b)
	if err != nil {
		panic(genError{fmt.Sprintf("typegen: %s: %v", id, err)})
	}
	d := &doc{id: id, root: v, sum: sha256.Sum256(b)}
	g.docs[id] = d
	return d
}

// locate walks a JSON pointer from a document's root.
func (g *gen) locate(d *doc, ptr string) loc {
	l := loc{doc: d, v: d.root}
	if ptr == "" {
		return l
	}
	if !strings.HasPrefix(ptr, "/") {
		g.fail(l, "%q is not a JSON pointer", ptr)
	}
	for _, raw := range strings.Split(ptr[1:], "/") {
		tok := unescapeToken(raw)
		var next *value
		switch l.v.kind {
		case 'o':
			next = l.v.vals[tok]
		case 'a':
			if i, err := strconv.Atoi(tok); err == nil && i >= 0 && i < len(l.v.items) {
				next = l.v.items[i]
			}
		}
		if next == nil {
			g.fail(l, "nothing at %q", tok)
		}
		l = l.child(next, tok)
	}
	return l
}

// deref follows $ref until it reaches a schema without one.
func (g *gen) deref(l loc) loc {
	for range 64 {
		ref, ok := l.v.text("$ref")
		if !ok {
			return l
		}
		l = g.resolve(l, ref)
	}
	g.fail(l, "a $ref chain longer than 64")
	return l
}

func (g *gen) resolve(from loc, ref string) loc {
	base, err := url.Parse(from.doc.id)
	if err != nil {
		g.fail(from, "%v", err)
	}
	u, err := base.Parse(ref)
	if err != nil {
		g.fail(from, "$ref %q: %v", ref, err)
	}
	frag := u.Fragment
	u.Fragment, u.RawFragment = "", ""
	return g.locate(g.load(u.String()), frag)
}

// defName names the type of a schema that is the target of a $ref or the
// generator's input: the last token of its pointer, or the document's title.
func (g *gen) defName(l loc) string {
	if l.ptr == "" {
		title, ok := l.v.text("title")
		if !ok {
			g.fail(l, "a whole document is named by its title, and it has none")
		}
		return goName(title)
	}
	return goName(unescapeToken(l.ptr[strings.LastIndex(l.ptr, "/")+1:]))
}

func (g *gen) claim(l loc, ident string) {
	if prev, ok := g.owner[ident]; ok && prev != l.String() {
		g.fail(l, "the Go name %s is already taken by %s", ident, prev)
	}
	g.owner[ident] = l.String()
}

// named declares the named type for the schema at l, once, and returns it.
func (g *gen) named(l loc, name string) typ {
	key := l.String()
	if t, ok := g.byLoc[key]; ok {
		return t
	}
	if l.v.kind != 'o' {
		g.fail(l, "a boolean schema has no Go type")
	}
	g.claim(l, name)
	class := g.classOf(l)
	t := typ{expr: name, class: class}
	g.byLoc[key] = t // before the body, so a cycle refers to it
	g.decls[name] = g.declare(l, name)
	return t
}

// classOf says, before declaring, what a named type's underlying type is.
func (g *gen) classOf(l loc) byte {
	s := l.v
	if ref, ok := s.text("$ref"); ok {
		return g.classOf(g.resolve(l, ref))
	}
	switch {
	case s.has("oneOf"):
		return 't'
	case s.has("const"), s.has("enum"):
		return 's'
	}
	tp, _ := s.text("type")
	switch tp {
	case "object":
		if !s.has("properties") && s.get("additionalProperties") != nil && s.get("additionalProperties").kind == 'o' {
			return 'm'
		}
		return 't'
	case "array":
		return 'l'
	}
	if tp == "" && s.has("properties") {
		return 't'
	}
	return 's'
}

// expr is the Go type of the schema at l in a position: a property, an item or
// a map value. hint names it when it needs a name of its own.
func (g *gen) expr(l loc, hint string) typ {
	s := l.v
	if s.kind != 'o' {
		g.fail(l, "a boolean schema has no Go type")
	}
	if ref, ok := s.text("$ref"); ok {
		target := g.resolve(l, ref)
		return g.named(target, g.defName(target))
	}
	g.refuse(l)
	if s.has("oneOf") || s.has("const") || s.has("enum") || isObject(s) {
		return g.named(l, hint)
	}
	return g.inline(l, hint)
}

// inline is the unnamed Go type of a scalar or array schema.
func (g *gen) inline(l loc, hint string) typ {
	s := l.v
	tp, _ := s.text("type")
	switch tp {
	case "string":
		return typ{"string", 's'}
	case "integer":
		return typ{"int64", 's'}
	case "number":
		return typ{"float64", 's'}
	case "boolean":
		return typ{"bool", 's'}
	case "array":
		items := s.get("items")
		if items == nil {
			g.fail(l, "an array with no items schema")
		}
		t := g.expr(l.child(items, "items"), hint+"Item")
		return typ{"[]" + t.expr, 'l'}
	case "null":
		g.fail(l, "type null has no Go type")
	case "":
		g.fail(l, "a schema with no type, $ref, oneOf, const or enum")
	}
	g.fail(l, "unknown type %q", tp)
	return typ{}
}

// refuse fails on what the generator does not type.
func (g *gen) refuse(l loc) {
	s := l.v
	for _, kw := range []string{"anyOf", "allOf"} {
		if s.has(kw) {
			g.fail(l, "%s is not typed; only a discriminated oneOf is", kw)
		}
	}
	if t := s.get("type"); t != nil && t.kind != 's' {
		g.fail(l, "a type list is not typed")
	}
}

func isObject(s *value) bool {
	tp, _ := s.text("type")
	return tp == "object" || (tp == "" && s.has("properties"))
}

// declare writes the declaration of the named type name for the schema at l.
func (g *gen) declare(l loc, name string) string {
	s := l.v
	var b strings.Builder
	writeDoc(&b, s, "")
	if ref, ok := s.text("$ref"); ok {
		target := g.resolve(l, ref)
		t := g.named(target, g.defName(target))
		fmt.Fprintf(&b, "type %s = %s\n", name, t.expr)
		return b.String()
	}
	g.refuse(l)
	switch {
	case s.has("oneOf"):
		g.union(&b, l, name)
	case s.has("const"):
		c := s.get("const")
		if c.kind != 's' {
			g.fail(l, "a const that is not a string is not typed")
		}
		fmt.Fprintf(&b, "type %s string\n\n", name)
		g.constants(&b, l, name, []string{c.str})
	case s.has("enum"):
		var vals []string
		for i, e := range s.get("enum").items {
			if e.kind != 's' {
				g.fail(l.child(e, "enum", strconv.Itoa(i)), "an enum value that is not a string is not typed")
			}
			vals = append(vals, e.str)
		}
		if len(vals) == 0 {
			g.fail(l, "an empty enum")
		}
		fmt.Fprintf(&b, "type %s string\n\n", name)
		g.constants(&b, l, name, vals)
	case isObject(s):
		g.object(&b, l, name)
	default:
		t := g.inline(l, name)
		fmt.Fprintf(&b, "type %s %s\n", name, t.expr)
	}
	return b.String()
}

func (g *gen) constants(b *strings.Builder, l loc, name string, vals []string) {
	b.WriteString("const (\n")
	for _, v := range vals {
		c := name + "Value"
		if isWord(v) {
			c = name + goName(v)
		}
		g.claim(l.child(nil, v), c)
		fmt.Fprintf(b, "\t%s %s = %s\n", c, name, strconv.Quote(v))
	}
	b.WriteString(")\n")
}

func (g *gen) object(b *strings.Builder, l loc, name string) {
	s := l.v
	props := s.get("properties")
	if props == nil {
		ap := s.get("additionalProperties")
		if ap == nil || ap.kind != 'o' {
			g.fail(l, "an object with no properties and no additionalProperties schema")
		}
		t := g.expr(l.child(ap, "additionalProperties"), name+"Value")
		fmt.Fprintf(b, "type %s map[string]%s\n", name, t.expr)
		return
	}
	if props.kind != 'o' {
		g.fail(l, "properties is not an object")
	}
	if ap := s.get("additionalProperties"); ap != nil && ap.kind == 'o' {
		g.fail(l.child(ap, "additionalProperties"), "an additionalProperties schema beside properties is not typed")
	}
	required := map[string]bool{}
	if r := s.get("required"); r != nil {
		for _, item := range r.items {
			required[item.str] = true
		}
	}
	fields := map[string]string{}
	fmt.Fprintf(b, "type %s struct {\n", name)
	for _, k := range props.keys {
		pl := l.child(props.vals[k], "properties", k)
		field := goName(k)
		if prev, ok := fields[field]; ok {
			g.fail(pl, "properties %q and %q are both the Go field %s", prev, k, field)
		}
		fields[field] = k
		if strings.ContainsAny(k, "`") {
			g.fail(pl, "a property name with a backquote")
		}
		t := g.expr(pl, name+field)
		expr, tag := t.expr, k
		if !required[k] {
			tag += ",omitempty"
			if t.class == 's' || t.class == 't' {
				expr = "*" + expr
			}
		}
		writeDoc(b, pl.v, "\t")
		fmt.Fprintf(b, "\t%s %s `json:%s`\n", field, expr, strconv.Quote(tag))
	}
	b.WriteString("}\n")
}

// union declares a discriminated oneOf as a struct of variant pointers.
func (g *gen) union(b *strings.Builder, l loc, name string) {
	s := l.v
	one := s.get("oneOf")
	if one.kind != 'a' || len(one.items) == 0 {
		g.fail(l, "oneOf is not a list of schemas")
	}
	type variant struct {
		at     loc // the oneOf item
		target loc // the item, its $ref followed
	}
	var vs []variant
	for i, item := range one.items {
		at := l.child(item, "oneOf", strconv.Itoa(i))
		if item.kind != 'o' {
			g.fail(at, "a boolean schema in a oneOf")
		}
		vs = append(vs, variant{at: at, target: g.deref(at)})
	}
	discriminant := func(v variant, p string) (string, bool) {
		ps := v.target.v.get("properties")
		pv := ps.get(p)
		if pv == nil {
			return "", false
		}
		pl := g.deref(v.target.child(pv, "properties", p))
		c := pl.v.get("const")
		if c == nil || c.kind != 's' {
			return "", false
		}
		return c.str, true
	}
	var prop string
	var consts []string
	first := vs[0].target.v.get("properties")
	if first != nil {
	candidates:
		for _, p := range first.keys {
			var cs []string
			for _, v := range vs {
				c, ok := discriminant(v, p)
				if !ok || slices.Contains(cs, c) {
					continue candidates
				}
				cs = append(cs, c)
			}
			prop, consts = p, cs
			break
		}
	}
	if prop == "" {
		g.fail(l, "a oneOf the generator cannot tell apart: its variants share no property with a different string const in each")
	}

	g.json = true
	type field struct{ name, typ, value string }
	var fields []field
	for i, v := range vs {
		fname := goName(consts[i])
		var t typ
		if _, isRef := v.at.v.text("$ref"); isRef {
			t = g.expr(v.at, "")
		} else {
			t = g.named(v.at, name+fname)
		}
		for _, f := range fields {
			if f.name == fname {
				g.fail(v.at, "two variants are both the Go field %s", fname)
			}
		}
		fields = append(fields, field{fname, t.expr, consts[i]})
	}
	if s.has("description") {
		b.WriteString("//\n")
	}
	fmt.Fprintf(b, "// %s is one of its variants, told apart by %q; exactly one field is set.\n", name, prop)
	fmt.Fprintf(b, "type %s struct {\n", name)
	for _, f := range fields {
		fmt.Fprintf(b, "\t%s *%s\n", f.name, f.typ)
	}
	b.WriteString("}\n\n")

	fmt.Fprintf(b, "// UnmarshalJSON decodes the variant that %q names.\n", prop)
	fmt.Fprintf(b, "func (u *%s) UnmarshalJSON(b []byte) error {\n", name)
	fmt.Fprintf(b, "\tvar probe struct {\n\t\tD *string `json:%s`\n\t}\n", strconv.Quote(prop))
	b.WriteString("\tif err := json.Unmarshal(b, &probe); err != nil {\n\t\treturn err\n\t}\n")
	fmt.Fprintf(b, "\tif probe.D == nil {\n\t\treturn fmt.Errorf(%s)\n\t}\n", strconv.Quote(name+": no "+strconv.Quote(prop)))
	fmt.Fprintf(b, "\t*u = %s{}\n\tswitch *probe.D {\n", name)
	for _, f := range fields {
		fmt.Fprintf(b, "\tcase %s:\n\t\tu.%s = new(%s)\n\t\treturn json.Unmarshal(b, u.%s)\n", strconv.Quote(f.value), f.name, f.typ, f.name)
	}
	fmt.Fprintf(b, "\t}\n\treturn fmt.Errorf(%s, *probe.D)\n}\n\n", strconv.Quote(name+": unknown "+prop+" %q"))

	b.WriteString("// MarshalJSON encodes the one variant set.\n")
	fmt.Fprintf(b, "func (u %s) MarshalJSON() ([]byte, error) {\n\tvar set []any\n", name)
	for _, f := range fields {
		fmt.Fprintf(b, "\tif u.%s != nil {\n\t\tset = append(set, u.%s)\n\t}\n", f.name, f.name)
	}
	fmt.Fprintf(b, "\tif len(set) != 1 {\n\t\treturn nil, fmt.Errorf(%s, len(set))\n\t}\n\treturn json.Marshal(set[0])\n}\n",
		strconv.Quote(name+": %d variants set, want 1"))
}

// writeDoc writes a schema's description and a date-time note as a doc comment.
func writeDoc(b *strings.Builder, s *value, indent string) {
	var lines []string
	if d, ok := s.text("description"); ok {
		lines = append(lines, strings.Split(strings.TrimSpace(d), "\n")...)
	}
	if f, ok := s.text("format"); ok && f == "date-time" {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, "A date-time (RFC 3339), kept as the string it was sent as.")
	}
	for _, line := range lines {
		if line = strings.TrimRight(line, " \t"); line == "" {
			fmt.Fprintf(b, "%s//\n", indent)
		} else {
			fmt.Fprintf(b, "%s// %s\n", indent, line)
		}
	}
}

func (g *gen) source(refs []string, pkg string) ([]byte, error) {
	var b strings.Builder
	b.WriteString("// Code generated by schemas types; DO NOT EDIT.\n//\n")
	for _, ref := range refs {
		fmt.Fprintf(&b, "// From %s\n", ref)
	}
	ids := make([]string, 0, len(g.docs))
	for id := range g.docs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		sum := g.docs[id].sum
		fmt.Fprintf(&b, "// %s sha256:%s\n", id, hex.EncodeToString(sum[:]))
	}
	fmt.Fprintf(&b, "\npackage %s\n\n", pkg)
	if g.json {
		b.WriteString("import (\n\t\"encoding/json\"\n\t\"fmt\"\n)\n\n")
	}
	names := make([]string, 0, len(g.decls))
	for n := range g.decls {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		b.WriteString(g.decls[n])
		b.WriteString("\n")
	}
	src, err := format.Source([]byte(b.String()))
	if err != nil {
		return nil, fmt.Errorf("typegen: the generated source does not parse: %w\n%s", err, b.String())
	}
	return src, nil
}

// goName makes an exported Go identifier of s: its runs of letters and digits,
// each with its first letter upper-cased ("needs_input" is NeedsInput,
// "inBuild" InBuild).
func goName(s string) string {
	var b strings.Builder
	upper := true
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			upper = true
			continue
		}
		if upper {
			r = unicode.ToUpper(r)
			upper = false
		}
		b.WriteRune(r)
	}
	n := b.String()
	if n == "" || !unicode.IsLetter([]rune(n)[0]) {
		n = "X" + n
	}
	return n
}

// isWord says whether a const or enum value names its constant: letters,
// digits, '_' and '-', and at most 32 of them. Any other value (a URL, a
// sentence) is the constant <Type>Value.
func isWord(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, r := range s {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if !(unicode.IsLetter(r) || r == '_' || (i > 0 && unicode.IsDigit(r))) {
			return false
		}
	}
	return true
}

func escapeToken(t string) string {
	return strings.ReplaceAll(strings.ReplaceAll(t, "~", "~0"), "/", "~1")
}

func unescapeToken(t string) string {
	return strings.ReplaceAll(strings.ReplaceAll(t, "~1", "/"), "~0", "~")
}
