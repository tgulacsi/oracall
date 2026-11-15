// Copyright 2024, 2026 Tamás Gulácsi. All rights reserved.
//
// SPDX-Licens-Identifier: Apache-2.0

package objects_test

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/UNO-SOFT/zlog/v2"
	_ "github.com/godror/godror"
	"github.com/google/renameio/v2"
	"github.com/tgulacsi/oracall/lib/objects"
)

var typesFn = filepath.Join("testdata", "funcs.types.json")

// requireDSN skips a test that needs a live Oracle schema unless a DSN is set.
func requireDSN(t *testing.T) {
	t.Helper()
	if os.Getenv("ORACALL_DSN") == "" && os.Getenv("BRUNO_OWNER_ID") == "" {
		t.Skip("ORACALL_DSN/BRUNO_OWNER_ID not set")
	}
}

func TestReadPackages(t *testing.T) {
	requireDSN(t)
	logger := zlog.NewT(t).SLog()
	ctx := zlog.NewSContext(context.Background(), logger)
	db, err := sql.Open("godror", cmp.Or(
		os.Getenv("ORACALL_DSN"), os.Getenv("BRUNO_OWNER_ID"),
	))
	if err != nil {
		t.Fatal(err)
	}

	tt, err := objects.NewTypes(ctx, db)
	if err != nil {
		t.Fatal(err)
	}

	const qry = `SELECT object_name FROM user_objects
		WHERE object_type = 'PACKAGE' AND
			object_name IN (
 'DB_ANYR',
 'DB_CASCO_LEKER',
 'DB_PGW_WS',
 'DB_WEB_GDPR',
 'DB_KAR_VEZENYLO4', 'DB_KAR_ONLINE', 'DB_KAR_MMB',
 'DB_KUT_WS',
 'DB_MMB2ABLAK',
 'DB_SAM',
 'DB_SPOOLSYS3',
			'DB_WEB', 'DB_WEB_PORTAL', 'DB_UPORTAL'
		)`
	rows, err := db.QueryContext(ctx, qry)
	if err != nil {
		t.Fatalf("%s: %+v", err, qry)
	}
	defer rows.Close()
	pkgs := make([]string, 0, 16)
	for rows.Next() {
		var pkg string
		if err = rows.Scan(&pkg); err != nil {
			t.Fatalf("scan %s: %+v", qry, err)
		}
		pkgs = append(pkgs, pkg)
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("%s: %+v", qry, err)
	}

	var wg sync.WaitGroup
	funcsCh := make(chan objects.Package, 1)
	for _, pkg := range pkgs {
		wg.Add(1)
		t.Run(pkg, func(t *testing.T) {
			defer wg.Done()
			t.Parallel()
			ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			defer cancel()
			P, err := tt.NewPackage(ctx, db, pkg)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					t.Skip(err)
				}
				t.Fatalf("%s: %+v", pkg, err)
			}
			funcsCh <- P
		})
	}
	t.Run("wait", func(t *testing.T) { t.Parallel(); wg.Wait(); close(funcsCh) })

	t.Run("funcs.proto", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		buf.WriteString(`
syntax = "proto3";

package objects;
option go_package = "github.com/tgulacsi/oracall/lib/objects/testdata";

` + objects.ProtoImports.String() + `
` + objects.ProtoExtends.String() + `
`)
		var svcs objects.Protobuf
		for pkg := range funcsCh {
			svcs.Services = append(svcs.Services, pkg.GenProto())
		}
		bw := bufio.NewWriter(&buf)
		svcs.Print(bw)
		bw.Flush()
		os.MkdirAll("testdata", 0755)
		os.WriteFile("testdata/funcs.proto", buf.Bytes(), 0664)
		if b, err := exec.CommandContext(ctx, "buf", "format", "-w", "testdata/funcs.proto").CombinedOutput(); err != nil {
			t.Fatalf("buf format: %s: %+v", string(b), err)
		}
	})
}

func TestReadTypes(t *testing.T) {
	requireDSN(t)
	logger := zlog.NewT(t).SLog()
	ctx := zlog.NewSContext(context.Background(), logger)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	db, err := sql.Open("godror", cmp.Or(os.Getenv("ORACALL_DSN"), os.Getenv("BRUNO_OWNER_ID")))
	if err != nil {
		t.Fatal(err)
	}
	types, err := objects.NewTypes(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	names, err := types.Names(ctx, flag.Args()...)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(len(names))
	fh, err := renameio.NewPendingFile(typesFn, renameio.WithPermissions(0644))
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Cleanup()
	enc := jsontext.NewEncoder(fh, jsontext.WithIndent("  "))
	if err = json.MarshalEncode(enc, types,
		json.DefaultOptionsV2(), json.OmitZeroStructFields(true),
	); err != nil {
		t.Fatal(err)
	}
	if err = fh.CloseAtomicallyReplace(); err != nil {
		t.Fatal(err)
	}
}

func TestWriteProtobufSpec(t *testing.T) {
	logger := zlog.NewT(t).SLog()
	ctx := zlog.NewSContext(context.Background(), logger)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	fh, err := os.Open(typesFn)
	if err != nil {
		t.Skip(err)
	}
	defer fh.Close()
	var types objects.Types
	if err = json.UnmarshalRead(fh, &types); err != nil {
		t.Fatal(err)
	}
	fh.Close()
	names, err := types.Names(ctx)
	if err != nil {
		t.Fatal(err)
	}

	pkg := "testdata"
	const goPackage = "github.com/tgulacsi/oracall/lib/objects/testdata"
	var buf, buf2 bytes.Buffer
	if err = objects.WriteTypesProto(ctx, &buf, pkg, goPackage, &types, names); err != nil {
		t.Fatal(err)
	}
	if err = objects.WriteOraConverters(ctx, &buf2, pkg, &types, names); err != nil {
		t.Fatal(err)
	}

	os.MkdirAll("testdata", 0755)
	os.WriteFile("testdata/funcs.proto", buf.Bytes(), 0664)
	os.WriteFile("testdata/funcs_ora.go", buf2.Bytes(), 0664)
	os.WriteFile("testdata/buf.gen.yaml", []byte(`version: v2
plugins:
  - local: ["go", "tool", "protoc-gen-go"]
    out: .
    opt:
      - paths=source_relative
  - local: ["go", "tool", "protoc-gen-go-grpc"]
    out: .
    opt:
      - paths=source_relative
  - local: ["go", "tool", "protoc-gen-go-json"]
    out: .
    opt:
      - paths=source_relative
  - local: ["go", "tool", "protoc-gen-go-vtproto"]
    out: .
    opt:
      - paths=source_relative
`), 0640)

	cmd := exec.CommandContext(ctx,
		//"protoc", "-I.", "-I../../../../../google/protobuf/timestamp.proto", "--go_out=_test.go",
		"buf", "generate",
		"funcs.proto")
	cmd.Dir = "testdata"
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%q\n%s\n%+v", cmd.Args, string(b), err)
	}

}

var procsFn = filepath.Join("testdata", "funcs_procs.json")

func TestReadProcedures(t *testing.T) {
	requireDSN(t)
	ctx := zlog.NewSContext(context.Background(), zlog.NewT(t).SLog())
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	db, err := sql.Open("godror", cmp.Or(os.Getenv("ORACALL_DSN"), os.Getenv("BRUNO_OWNER_ID")))
	if err != nil {
		t.Fatal(err)
	}
	procs, err := objects.ReadProcedures(ctx, db, flag.Args()...)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("found %d procedures", len(procs.Items))
	fh, err := renameio.NewPendingFile(procsFn, renameio.WithPermissions(0644))
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Cleanup()
	enc := jsontext.NewEncoder(fh, jsontext.WithIndent("  "))
	if err = json.MarshalEncode(enc, procs,
		json.DefaultOptionsV2(), json.OmitZeroStructFields(true),
	); err != nil {
		t.Fatal(err)
	}
	if err = fh.CloseAtomicallyReplace(); err != nil {
		t.Fatal(err)
	}
}

func TestWriteProcedureWrappers(t *testing.T) {
	ctx := zlog.NewSContext(context.Background(), zlog.NewT(t).SLog())
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	// Load type metadata
	var types objects.Types
	if fh, err := os.Open(typesFn); err != nil {
		t.Skip("no types file:", err)
	} else {
		if err = json.UnmarshalRead(fh, &types); err != nil {
			fh.Close()
			t.Fatal(err)
		}
		fh.Close()
	}

	// Load procedure metadata
	fh, err := os.Open(procsFn)
	if err != nil {
		t.Skip("no procedures file:", err)
	}
	defer fh.Close()
	var procs objects.Procedures
	if err = json.UnmarshalRead(fh, &procs); err != nil {
		t.Fatal(err)
	}
	fh.Close()

	t.Logf("generating wrappers for %d procedures", len(procs.Items))

	pkg := "testdata"
	var buf bytes.Buffer
	if err = procs.WriteProceduresFile(ctx, &buf, pkg, &types); err != nil {
		t.Fatal(err)
	}

	os.MkdirAll("testdata", 0755)
	if err = os.WriteFile("testdata/funcs_procs_ora.go", buf.Bytes(), 0664); err != nil {
		t.Fatal(err)
	}
}
