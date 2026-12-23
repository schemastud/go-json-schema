package feed_test

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	jsonschema "github.com/schemastud/go-json-schema"
	"github.com/schemastud/go-json-schema/typegen/internal/feed"
)

const id = "https://example.test/schema/feed.json"

const (
	inventory = `{"schema":"https://example.test/schema/feed.json","kind":"inventory","source":"desk-1","seq":7,
		"takenAt":"2026-12-23T10:00:00.250Z","totals":{"books":12,"shelves":{"open":1,"closed":1}},
		"shelves":[
			{"id":"a","label":{"mode":"plain","text":"Poetry"},"open":true,"size":9,"rating":4.5,"tags":["verse"],"checkedAt":"2026-12-22T09:00:00Z"},
			{"id":"b","label":{"mode":"none"},"open":false,"size":3}],
		"loans":{"a":2,"b":0}}`
	change = `{"schema":"https://example.test/schema/feed.json","kind":"change","source":"desk-1","seq":8,
		"takenAt":"2026-12-23T10:05:00Z","added":1,"removed":0}`
	notice = `{"schema":"https://example.test/schema/feed.json","kind":"notice","source":"desk-2","seq":1,
		"takenAt":"2026-12-23T10:06:00Z","notice":{"what":"overdue","books":2,"since":"2026-12-01T00:00:00Z"}}`
	shortLabel = `{"schema":"https://example.test/schema/feed.json","kind":"inventory","source":"desk-3","seq":0,
		"takenAt":"2026-12-23T10:00:00Z","totals":{"books":0,"shelves":{"open":0,"closed":1}},
		"shelves":[{"id":"c","label":{"mode":"short","text":"Bio"},"open":false,"size":0}]}`
)

func registry(t *testing.T) *jsonschema.Registry {
	t.Helper()
	reg := jsonschema.NewRegistry()
	if err := reg.AddFS(os.DirFS("../../testdata"), "feed.json"); err != nil {
		t.Fatal(err)
	}
	return reg
}

// valid checks an instance against a $defs entry, so the round trips are of
// instances the schema accepts.
func valid(t *testing.T, reg *jsonschema.Registry, def, instance string) {
	t.Helper()
	s, err := reg.Schema(id + "#/$defs/" + def)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Validate([]byte(instance)); err != nil {
		t.Fatalf("the instance is not a valid %s:\n%v", def, err)
	}
}

// sameJSON compares two documents as JSON values.
func sameJSON(t *testing.T, got []byte, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("re-encoded\n%s\nwant\n%s", got, want)
	}
}

func TestMessageRoundTrips(t *testing.T) {
	reg := registry(t)
	for _, tc := range []struct {
		name, instance string
		set            func(feed.Message) bool
	}{
		{"inventory", inventory, func(m feed.Message) bool { return m.Inventory != nil && m.Change == nil && m.Notice == nil }},
		{"change", change, func(m feed.Message) bool { return m.Change != nil && m.Inventory == nil && m.Notice == nil }},
		{"notice", notice, func(m feed.Message) bool { return m.Notice != nil && m.Inventory == nil && m.Change == nil }},
		{"short label", shortLabel, func(m feed.Message) bool { return m.Inventory != nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			valid(t, reg, "Message", tc.instance)
			var m feed.Message
			if err := json.Unmarshal([]byte(tc.instance), &m); err != nil {
				t.Fatal(err)
			}
			if !tc.set(m) {
				t.Fatalf("decoded into the wrong variant: %+v", m)
			}
			out, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			sameJSON(t, out, tc.instance)
		})
	}
}

func TestDecodedValues(t *testing.T) {
	var m feed.Message
	if err := json.Unmarshal([]byte(inventory), &m); err != nil {
		t.Fatal(err)
	}
	inv := m.Inventory
	if inv.Kind != feed.InventoryKindInventory || inv.Schema != feed.VersionValue {
		t.Errorf("kind %q, schema %q", inv.Kind, inv.Schema)
	}
	// A date-time stays the string it was sent as.
	if inv.TakenAt != "2026-12-23T10:00:00.250Z" {
		t.Errorf("takenAt %q", inv.TakenAt)
	}
	a, b := inv.Shelves[0], inv.Shelves[1]
	if a.Label.Plain == nil || a.Label.Plain.Text != "Poetry" || a.Label.Plain.Mode != feed.LabelPlainModePlain {
		t.Errorf("label of a: %+v", a.Label)
	}
	if b.Label.None == nil || b.Label.Plain != nil {
		t.Errorf("label of b: %+v", b.Label)
	}
	if a.Rating == nil || *a.Rating != 4.5 || b.Rating != nil {
		t.Errorf("ratings %v, %v", a.Rating, b.Rating)
	}
	if b.Tags != nil || b.CheckedAt != nil {
		t.Errorf("b has optional fields set: %+v", b)
	}
	if inv.Loans["a"] != 2 {
		t.Errorf("loans %v", inv.Loans)
	}

	var n feed.Message
	if err := json.Unmarshal([]byte(notice), &n); err != nil {
		t.Fatal(err)
	}
	if n.Notice.Notice.What != feed.NoticeNoticeWhatOverdue {
		t.Errorf("what %q", n.Notice.Notice.What)
	}
}

// TestNarrowerUnion: Incoming takes an inventory and a notice, and refuses a
// change.
func TestNarrowerUnion(t *testing.T) {
	reg := registry(t)
	for _, instance := range []string{inventory, notice} {
		valid(t, reg, "Incoming", instance)
		var in feed.Incoming
		if err := json.Unmarshal([]byte(instance), &in); err != nil {
			t.Fatal(err)
		}
		out, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		sameJSON(t, out, instance)
	}
	var in feed.Incoming
	if err := json.Unmarshal([]byte(change), &in); err == nil || !strings.Contains(err.Error(), `unknown kind "change"`) {
		t.Errorf("a change decoded as Incoming: %v", err)
	}
}

func TestLogRoundTrips(t *testing.T) {
	reg := registry(t)
	log := "[" + inventory + "," + change + "," + notice + "]"
	valid(t, reg, "Log", log)
	var l feed.Log
	if err := json.Unmarshal([]byte(log), &l); err != nil {
		t.Fatal(err)
	}
	if len(l) != 3 || l[0].Inventory == nil || l[1].Change == nil || l[2].Notice == nil {
		t.Fatalf("decoded %+v", l)
	}
	out, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	sameJSON(t, out, log)
}

func TestUnionRefusals(t *testing.T) {
	for _, tc := range []struct{ instance, says string }{
		{`{"kind":"audit","seq":1}`, `Message: unknown kind "audit"`},
		{`{"seq":1}`, `Message: no "kind"`},
		{`{"kind":3}`, `cannot unmarshal number`},
		{`[]`, `cannot unmarshal array`},
	} {
		var m feed.Message
		if err := json.Unmarshal([]byte(tc.instance), &m); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v, want an error saying %q", tc.instance, err, tc.says)
		}
	}
	var l feed.Label
	if err := json.Unmarshal([]byte(`{"mode":"loud","text":"x"}`), &l); err == nil || !strings.Contains(err.Error(), `Label: unknown mode "loud"`) {
		t.Errorf("an unknown mode: %v", err)
	}

	// Marshalling wants exactly one variant.
	if _, err := json.Marshal(feed.Message{}); err == nil || !strings.Contains(err.Error(), "0 variants set, want 1") {
		t.Errorf("an empty Message: %v", err)
	}
	two := feed.Message{Change: &feed.Change{}, Notice: &feed.Notice{}}
	if _, err := json.Marshal(two); err == nil || !strings.Contains(err.Error(), "2 variants set, want 1") {
		t.Errorf("two variants: %v", err)
	}
}

// TestBuilt: a value built in Go encodes to an instance the schema accepts.
func TestBuilt(t *testing.T) {
	rating := 3.0
	m := feed.Message{Inventory: &feed.Inventory{
		Schema:  feed.VersionValue,
		Kind:    feed.InventoryKindInventory,
		Source:  "desk-9",
		Seq:     1,
		TakenAt: "2026-12-23T11:00:00Z",
		Totals:  feed.Totals{Books: 1, Shelves: feed.TotalsShelves{Open: 1}},
		Shelves: []feed.Shelf{{
			Id:     "z",
			Label:  feed.Label{Short: &feed.LabelShort{Mode: feed.LabelShortModeShort, Text: "Zin"}},
			Open:   true,
			Size:   1,
			Rating: &rating,
		}},
	}}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	valid(t, registry(t), "Message", string(out))
}
