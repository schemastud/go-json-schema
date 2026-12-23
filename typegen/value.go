package typegen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// value is a JSON value that keeps the order of an object's keys, which the
// generator follows for struct fields.
type value struct {
	kind  byte // 'o' object, 'a' array, 's' string, 'n' number, 'b' bool, 'z' null
	keys  []string
	vals  map[string]*value
	items []*value
	str   string
	num   string
	b     bool
}

func parse(b []byte) (*value, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := parseValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("data after the JSON value")
	}
	return v, nil
}

func parseValue(dec *json.Decoder) (*value, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			v := &value{kind: 'o', vals: map[string]*value{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k := kt.(string)
				child, err := parseValue(dec)
				if err != nil {
					return nil, err
				}
				if _, dup := v.vals[k]; !dup {
					v.keys = append(v.keys, k)
				}
				v.vals[k] = child
			}
			_, err := dec.Token()
			return v, err
		case '[':
			v := &value{kind: 'a'}
			for dec.More() {
				child, err := parseValue(dec)
				if err != nil {
					return nil, err
				}
				v.items = append(v.items, child)
			}
			_, err := dec.Token()
			return v, err
		}
		return nil, fmt.Errorf("unexpected %v", t)
	case string:
		return &value{kind: 's', str: t}, nil
	case json.Number:
		return &value{kind: 'n', num: string(t)}, nil
	case bool:
		return &value{kind: 'b', b: t}, nil
	case nil:
		return &value{kind: 'z'}, nil
	}
	return nil, fmt.Errorf("unexpected token %v", tok)
}

// get returns the member k of an object, or nil.
func (v *value) get(k string) *value {
	if v == nil || v.kind != 'o' {
		return nil
	}
	return v.vals[k]
}

// has says whether an object has the member k.
func (v *value) has(k string) bool { return v.get(k) != nil }

// text returns the member k when it is a string.
func (v *value) text(k string) (string, bool) {
	m := v.get(k)
	if m == nil || m.kind != 's' {
		return "", false
	}
	return m.str, true
}
