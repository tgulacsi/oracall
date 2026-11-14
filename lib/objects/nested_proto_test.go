// Copyright 2026 Tamás Gulácsi
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package objects_test

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tgulacsi/oracall/lib/objects"
)

// TestNestedProtoCompiles writes the ORACALL_NEST service proto (with the real
// imports) and compiles it with buf, proving that every message reference —
// including the collection wrapper messages — resolves and the file is valid
// proto. It needs an Oracle schema (skips without a DSN).
func TestNestedProtoCompiles(t *testing.T) {
	dsn := os.Getenv("ORACALL_DSN")
	if dsn == "" {
		dsn = os.Getenv("GODROR_TEST_DSN")
	}
	if dsn == "" {
		t.Skip("no DSN")
	}
	db, err := sql.Open("godror", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()

	execSQLScript(t, db, nestedPackageDDL)
	// The fixture is schema-visible; drop it so schema-wide generation tests
	// that run later in this package see a clean catalog.
	t.Cleanup(func() {
		if _, err := db.Exec("DROP PACKAGE " + nestedPackage); err != nil {
			t.Logf("drop %s: %v", nestedPackage, err)
		}
	})

	tt, err := objects.NewTypes(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	P, err := tt.NewPackage(ctx, db, nestedPackage)
	if err != nil {
		t.Fatal(err)
	}
	var svcs objects.Protobuf
	svcs.Services = append(svcs.Services, P.GenProto())

	var buf bytes.Buffer
	buf.WriteString(`
syntax = "proto3";

package objects;
option go_package = "github.com/tgulacsi/oracall/lib/objects/testdata";

` + objects.ProtoImports.String() + "\n" + objects.ProtoExtends.String() + "\n")
	svcs.Print(&buf)
	proto := buf.String()

	dir := t.TempDir()
	fn := filepath.Join(dir, "nest.proto")
	if err := os.WriteFile(fn, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(ctx, "buf", "build", "-o", filepath.Join(dir, "nest.bin"), fn).CombinedOutput(); err != nil {
		t.Fatalf("buf build: %v\n%s\n---proto---\n%s", err, out, proto)
	}

	// Both dimensions of the table-of-table must survive, and the collection
	// wrapper messages must carry their element field.
	for _, want := range []string{
		"repeated Demo_OracallNest_NumTt Tabs = 1",
		"repeated string elem = 1 [(oracall_field_type) = \"NUMBER\"];",
		"message Demo_OracallNest_NumTt {",
		"option (oracall_object_type) = \"DEMO.ORACALL_NEST.NUM_TT\";",
	} {
		if !strings.Contains(proto, want) {
			t.Errorf("proto missing %q:\n%s", want, proto)
		}
	}
	// Scalar arguments must not produce a bogus "VARCHAR2(32767)" message.
	if strings.Contains(proto, "Varchar2(") {
		t.Errorf("proto has a scalar-as-message declaration:\n%s", proto)
	}
}
