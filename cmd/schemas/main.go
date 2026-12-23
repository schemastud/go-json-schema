// Command schemas works with JSON Schema documents.
//
//	schemas types --ref <$id[#fragment]> [--ref ...] --package <name> [--out <file>] <schema files or folders>
//
// types loads the named files, and every *.json file in the named folders, into
// one registry, and writes the Go types reachable from each ref, gofmt'd, to the
// file (or to standard output with no --out). See package typegen for the
// mapping.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	jsonschema "github.com/schemastud/go-json-schema"
	"github.com/schemastud/go-json-schema/typegen"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "schemas:", err)
		os.Exit(1)
	}
}

const usage = "usage: schemas types --ref <$id[#fragment]> [--ref ...] --package <name> [--out <file>] <schema files or folders>"

type refList []string

func (r *refList) String() string     { return strings.Join(*r, ",") }
func (r *refList) Set(v string) error { *r = append(*r, v); return nil }

func run(args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] != "types" {
		return errors.New(usage)
	}
	fl := flag.NewFlagSet("types", flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	var refs refList
	fl.Var(&refs, "ref", "")
	pkg := fl.String("package", "", "")
	out := fl.String("out", "", "")
	if err := fl.Parse(args[1:]); err != nil {
		return fmt.Errorf("%v\n%s", err, usage)
	}
	if len(refs) == 0 || *pkg == "" || fl.NArg() == 0 {
		return errors.New(usage)
	}
	reg := jsonschema.NewRegistry()
	for _, p := range fl.Args() {
		if err := load(reg, p); err != nil {
			return err
		}
	}
	src, err := typegen.Generate(reg, *pkg, refs...)
	if err != nil {
		return err
	}
	if *out == "" {
		_, err := stdout.Write(src)
		return err
	}
	return os.WriteFile(*out, src, 0o644)
}

// load adds a file, or every *.json file under a folder.
func load(reg *jsonschema.Registry, p string) error {
	info, err := os.Stat(p)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return reg.AddFS(os.DirFS(filepath.Dir(p)), filepath.Base(p))
	}
	var files []string
	err = fs.WalkDir(os.DirFS(p), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".json") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("%s: no .json file", p)
	}
	return reg.AddFS(os.DirFS(p), files...)
}
