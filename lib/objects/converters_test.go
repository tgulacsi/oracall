// Copyright 2026 Tamás Gulácsi. All rights reserved.
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package objects_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	jsonv2 "encoding/json/v2"

	"github.com/tgulacsi/oracall/lib/objects"
)

// loadTypes reads the committed type snapshot, which is produced from a live
// catalog by TestReadTypes. Everything below is therefore Oracle-free.
func loadTypes(t *testing.T) *objects.Types {
	t.Helper()
	fh, err := os.Open(typesFn)
	if err != nil {
		t.Skip(err)
	}
	defer fh.Close()
	var tt objects.Types
	if err := jsonv2.UnmarshalRead(fh, &tt); err != nil {
		t.Fatal(err)
	}
	names, err := tt.Names(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 {
		t.Fatal("no types in snapshot")
	}
	return &tt
}

// TestWriteOraConvertersGolden pins the converter writer against the committed
// funcs_ora.go. The test is Oracle-free: both sides derive from the tracked
// funcs.types.json snapshot.
func TestWriteOraConvertersGolden(t *testing.T) {
	tt := loadTypes(t)
	names, err := tt.Names(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := objects.WriteOraConverters(context.Background(), &buf, "testdata", tt, names); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/funcs_ora.go")
	if err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); got != string(want) {
		t.Errorf("funcs_ora.go is stale; regenerate with TestWriteProtobufSpec\n%s",
			firstDiff(string(want), got))
	}
}

// TestWriteFiles checks the pair of artifacts the `oracall objects` command
// writes: a self-contained .proto and the matching converters.
func TestWriteFiles(t *testing.T) {
	tt := loadTypes(t)
	ctx := context.Background()
	names, err := tt.Names(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := objects.WriteFiles(ctx, t.TempDir(), "../evil", "", tt, names); err == nil {
		t.Error("WriteFiles accepted a path-like package name")
	}

	dir := t.TempDir()
	protoFn, oraFn, err := objects.WriteFiles(ctx, dir, "testdata",
		"github.com/tgulacsi/oracall/lib/objects/testdata", tt, names)
	if err != nil {
		t.Fatal(err)
	}
	if opl := filepath.Join(dir, "testdata.proto"); protoFn != opl {
		t.Errorf("proto path = %q, want %q", protoFn, opl)
	}
	if opl := filepath.Join(dir, "testdata_ora.go"); oraFn != opl {
		t.Errorf("converters path = %q, want %q", oraFn, opl)
	}

	proto, err := os.ReadFile(protoFn)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"package testdata;",
		`option go_package = "github.com/tgulacsi/oracall/lib/objects/testdata";`,
		// records and their collection wrappers are both present
		"message Demo_DemoObjT {",
		"repeated Demo_DemoObjT elem = 1",
		"message Demo_PairPy {",
	} {
		if !strings.Contains(string(proto), want) {
			t.Errorf("proto lacks %q", want)
		}
	}

	conv, err := os.ReadFile(oraFn)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"package testdata\n",
		"github.com/godror/godror",
		"func (x Demo_DemoObjT) ObjectTypeName() string { return \"DEMO.DEMO_OBJ_T\" }",
		"func (x *Demo_NestedProbe_OuterRec) OraBinds(",
	} {
		if !strings.Contains(string(conv), want) {
			t.Errorf("converters lack %q", want)
		}
	}
}

// TestGeneratedConvertersCompile compiles the committed generated pair with
// the Go toolchain. It is a plain `go build`, so no database and no buf are
// needed; it catches converter code that references missing messages or
// fields.
func TestGeneratedConvertersCompile(t *testing.T) {
	dir, err := os.MkdirTemp(".", "conv_compile_")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	for _, name := range []string{"funcs.pb.go", "funcs_ora.go"} {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "build", "./"+filepath.Base(dir)+"/")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
}

func firstDiff(want, got string) string {
	wl, gl := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(wl) && i < len(gl); i++ {
		if wl[i] != gl[i] {
			return "first difference at line " + strconv.Itoa(i+1) + ":\n- " + wl[i] + "\n+ " + gl[i]
		}
	}
	return "line count differs: want " + strconv.Itoa(len(wl)) + ", got " + strconv.Itoa(len(gl))
}
