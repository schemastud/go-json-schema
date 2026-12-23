package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const feed = "https://example.test/schema/feed.json"

func TestTypesWritesTheGoldenFile(t *testing.T) {
	want, err := os.ReadFile("../../typegen/internal/feed/feed.go")
	if err != nil {
		t.Fatal(err)
	}
	refs := []string{"--ref", feed + "#/$defs/Message", "--ref", feed + "#/$defs/Incoming", "--ref", feed + "#/$defs/Log"}

	// A file, to standard output.
	var stdout bytes.Buffer
	args := append(append([]string{"types"}, refs...), "--package", "feed", "../../typegen/testdata/feed.json")
	if err := run(args, &stdout); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stdout.Bytes(), want) {
		t.Error("types on the file does not write internal/feed/feed.go")
	}

	// A folder, to --out. The folder also holds refused.json, which loads and is
	// not generated.
	out := filepath.Join(t.TempDir(), "feed.go")
	args = append(append([]string{"types"}, refs...), "--package", "feed", "--out", out, "../../typegen/testdata")
	if err := run(args, &stdout); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("types on the folder does not write internal/feed/feed.go")
	}
}

func TestTypesRefuses(t *testing.T) {
	for _, tc := range []struct {
		args []string
		says string
	}{
		{nil, "usage"},
		{[]string{"lint"}, "usage"},
		{[]string{"types", "--package", "feed", "../../typegen/testdata"}, "usage"},
		{[]string{"types", "--ref", feed, "../../typegen/testdata"}, "usage"},
		{[]string{"types", "--ref", feed, "--package", "feed"}, "usage"},
		{[]string{"types", "--ref", feed, "--package", "feed", "nowhere"}, "nowhere"},
		{[]string{"types", "--ref", "https://example.test/schema/refused.json#/$defs/AnyOf", "--package", "x", "../../typegen/testdata"}, "anyOf"},
	} {
		if err := run(tc.args, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("run(%q): %v, want an error saying %q", tc.args, err, tc.says)
		}
	}
}
