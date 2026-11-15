// Copyright 2026 Tamás Gulácsi. All rights reserved.
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package objects_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/godror/godror"
	"github.com/tgulacsi/oracall/lib/objects"
)

// bindTestSource is the generated package's own test: it builds the wrapper
// values with the generated WriteObject methods, writes them into real godror
// objects of the ORACALL_NEST collection types, scans them back with the
// generated Scan methods and compares.
const bindTestSource = `package %[1]s

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/godror/godror"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// isOracleCode reports whether err is an Oracle error with the given code.
func isOracleCode(err error, code int) bool {
	var coder interface{ Code() int }
	return errors.As(err, &coder) && coder.Code() == code
}

// oraBinder is implemented by the generated OraBinds methods.
type oraBinder interface {
	OraBinds(prefix string, args []any) (stmts []string, binds []any)
}

// execAssembled builds the record field by field (OraBinds) inside the call's
// own DECLARE block and binds only the resulting pieces. This is the direct
// alternative to setting record-valued attributes, which ODPI-C cannot do
// (ORA-21602, GODROR.md) -- no Execer and no extra round trip is involved.
func execAssembled(t *testing.T, db *sql.DB, varType, proc string, x oraBinder, out any) error {
	t.Helper()
	stmts, binds := x.OraBinds("v", nil)
	var sb strings.Builder
	sb.WriteString("DECLARE\n  v " + varType + ";\nBEGIN\n")
	for _, s := range stmts {
		sb.WriteString("  " + s + ";\n")
	}
	binds = append(binds, sql.Out{Dest: out})
	fmt.Fprintf(&sb, "  %%s(v, :%%d);\nEND;", proc, len(binds))
	_, err := db.ExecContext(context.Background(), sb.String(), binds...)
	return err
}

// The generated wrappers must be directly bindable: ObjectWriter for IN and
// ObjectScanner for OUT. Both need ObjectTypeName. ObjectTypeName and
// WriteObject use value receivers because godror dereferences pointer
// arguments before its interface type switch; Scan must stay on the pointer.
var (
	_ godror.ObjectWriter  = Demo_OracallNest_NumTt{}
	_ godror.ObjectScanner = (*Demo_OracallNest_NumTt)(nil)
	_ godror.ObjectWriter  = Demo_OracallNest_NumTtTt{}
	_ godror.ObjectScanner = (*Demo_OracallNest_NumTtTt)(nil)
	_ godror.ObjectWriter  = Demo_OracallNest_RecTab{}
	_ godror.ObjectScanner = (*Demo_OracallNest_RecTab)(nil)
	_ godror.ObjectWriter  = Demo_OracallNest_OuterR{}
	_ godror.ObjectScanner = (*Demo_OracallNest_OuterR)(nil)
)

func TestBind(t *testing.T) {
	db, err := sql.Open("godror", os.Getenv("ORACALL_DSN"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	ctx := context.Background()

	roundTrip := func(t *testing.T, typeName string, want, got any) {
		t.Helper()
		ot, err := godror.GetObjectType(ctx, db, typeName)
		if err != nil { t.Fatalf("GetObjectType(%%s): %%v", typeName, err) }
		o, err := ot.NewObject()
		if err != nil { t.Fatalf("NewObject: %%v", err) }
		defer o.Close()
		w := want.(interface{ WriteObject(*godror.Object) error })
		if err := w.WriteObject(o); err != nil { t.Fatalf("WriteObject(%%s): %%v", typeName, err) }
		g := got.(interface{ Scan(any) error })
		if err := g.Scan(o); err != nil { t.Fatalf("Scan(%%s): %%v", typeName, err) }
	}

	t.Run("table_of_scalar", func(t *testing.T) {
		want := &Demo_OracallNest_NumTt{Elem: []string{"1", "2", "3"}}
		var got Demo_OracallNest_NumTt
		roundTrip(t, "ORACALL_NEST.NUM_TT", want, &got)
		if !reflect.DeepEqual(got.Elem, want.Elem) {
			t.Errorf("NUM_TT round-trip = %%v, want %%v", got.Elem, want.Elem)
		}
	})

	t.Run("table_of_table", func(t *testing.T) {
		want := &Demo_OracallNest_NumTtTt{Elem: []*Demo_OracallNest_NumTt{
			{Elem: []string{"4", "5"}},
			{Elem: []string{"6"}},
		}}
		var got Demo_OracallNest_NumTtTt
		roundTrip(t, "ORACALL_NEST.NUM_TT_TT", want, &got)
		if len(got.Elem) != len(want.Elem) {
			t.Fatalf("NUM_TT_TT round-trip has %%d inner tables, want %%d", len(got.Elem), len(want.Elem))
		}
		for i := range want.Elem {
			if !reflect.DeepEqual(got.Elem[i].Elem, want.Elem[i].Elem) {
				t.Errorf("NUM_TT_TT[%%d] = %%v, want %%v", i, got.Elem[i].Elem, want.Elem[i].Elem)
			}
		}
	})

	t.Run("table_of_record", func(t *testing.T) {
		want := &Demo_OracallNest_RecTab{Elem: []*Demo_OracallNest_InnerR{
			{Num: "7", Txt: "seven"},
			{Num: "8", Txt: "eight", Dt: timestamppb.New(time.Date(2024, 1, 2, 5, 0, 0, 0, time.UTC))},
		}}
		var got Demo_OracallNest_RecTab
		roundTrip(t, "ORACALL_NEST.REC_TAB", want, &got)
		if len(got.Elem) != len(want.Elem) {
			t.Fatalf("REC_TAB round-trip has %%d records, want %%d", len(got.Elem), len(want.Elem))
		}
		for i := range want.Elem {
			if got.Elem[i].Num != want.Elem[i].Num || got.Elem[i].Txt != want.Elem[i].Txt {
				t.Errorf("REC_TAB[%%d] = {%%q,%%q}, want {%%q,%%q}", i,
					got.Elem[i].Num, got.Elem[i].Txt, want.Elem[i].Num, want.Elem[i].Txt)
			}
			if want.Elem[i].Dt != nil && (got.Elem[i].Dt == nil ||
				got.Elem[i].Dt.AsTime().Unix() != want.Elem[i].Dt.AsTime().Unix()) {
				t.Errorf("REC_TAB[%%d].Dt = %%v, want %%v", i, got.Elem[i].Dt, want.Elem[i].Dt)
			}
		}
	})
}

// TestDirectBind calls the fixture procedures through database/sql without any
// hand-written object plumbing: the IN value travels through godror's
// ObjectWriter path and the OUT destination through ObjectScanner, both driven
// by the generated ObjectTypeName/WriteObject/Scan methods.
func TestDirectBind(t *testing.T) {
	db, err := sql.Open("godror", os.Getenv("ORACALL_DSN"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	ctx := context.Background()

	t.Run("table_of_scalar", func(t *testing.T) {
		want := &Demo_OracallNest_NumTt{Elem: []string{"1", "2", "3"}}
		var got Demo_OracallNest_NumTt
		if _, err := db.ExecContext(ctx,
			"BEGIN ORACALL_NEST.P_NUM_TT(:1, :2); END;",
			want, sql.Out{Dest: &got},
		); err != nil {
			t.Fatalf("P_NUM_TT: %%v", err)
		}
		if !reflect.DeepEqual(got.Elem, want.Elem) {
			t.Errorf("NUM_TT direct bind = %%v, want %%v", got.Elem, want.Elem)
		}
	})

	t.Run("table_of_scalar_empty", func(t *testing.T) {
		want := &Demo_OracallNest_NumTt{}
		var got Demo_OracallNest_NumTt
		if _, err := db.ExecContext(ctx,
			"BEGIN ORACALL_NEST.P_NUM_TT(:1, :2); END;",
			want, sql.Out{Dest: &got},
		); err != nil {
			t.Fatalf("P_NUM_TT(empty): %%v", err)
		}
		if len(got.Elem) != 0 {
			t.Errorf("NUM_TT empty direct bind = %%v, want none", got.Elem)
		}
	})

	t.Run("scalar_direct", func(t *testing.T) {
		var got int64
		if _, err := db.ExecContext(ctx,
			"BEGIN ORACALL_NEST.P_SCALAR(:1, :2); END;",
			int64(7), sql.Out{Dest: &got},
		); err != nil {
			t.Fatalf("P_SCALAR: %%v", err)
		}
		if got != 7 {
			t.Errorf("P_SCALAR out = %%d, want 7", got)
		}
	})

	t.Run("leaf_record_with_scalar_out", func(t *testing.T) {
		in := &Demo_OracallNest_InnerR{Num: "8", Txt: "eight"}
		var txt string
		if _, err := db.ExecContext(ctx,
			"BEGIN ORACALL_NEST.P_INNER_R(:1, :2); END;",
			in, sql.Out{Dest: &txt},
		); err != nil {
			t.Fatalf("P_INNER_R: %%v", err)
		}
		if txt != "eight" {
			t.Errorf("P_INNER_R out = %%q, want eight", txt)
		}
	})

	t.Run("table_of_table", func(t *testing.T) {
		want := &Demo_OracallNest_NumTtTt{Elem: []*Demo_OracallNest_NumTt{
			{Elem: []string{"4", "5"}},
			{Elem: []string{"6"}},
		}}
		var got Demo_OracallNest_NumTtTt
		if _, err := db.ExecContext(ctx,
			"BEGIN ORACALL_NEST.P_NUM_TT_TT(:1, :2); END;",
			want, sql.Out{Dest: &got},
		); err != nil {
			if isOracleCode(err, 30757) {
				// godror cannot bind a table-of-table: see GODROR.md
				// ("nested collection element metadata / ORA-30757").
				t.Skipf("known godror gap (ORA-30757): %%v", err)
			}
			t.Fatalf("P_NUM_TT_TT: %%v", err)
		}
		if len(got.Elem) != len(want.Elem) {
			t.Fatalf("NUM_TT_TT direct bind has %%d inner tables, want %%d", len(got.Elem), len(want.Elem))
		}
		for i := range want.Elem {
			if !reflect.DeepEqual(got.Elem[i].Elem, want.Elem[i].Elem) {
				t.Errorf("NUM_TT_TT[%%d] = %%v, want %%v", i, got.Elem[i].Elem, want.Elem[i].Elem)
			}
		}
	})

	t.Run("table_of_record", func(t *testing.T) {
		want := &Demo_OracallNest_RecTab{Elem: []*Demo_OracallNest_InnerR{
			{Num: "7", Txt: "seven"},
			{Num: "8", Txt: "eight", Dt: timestamppb.New(time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC))},
		}}
		var got Demo_OracallNest_RecTab
		if _, err := db.ExecContext(ctx,
			"BEGIN ORACALL_NEST.P_REC_TAB(:1, :2); END;",
			want, sql.Out{Dest: &got},
		); err != nil {
			t.Fatalf("P_REC_TAB: %%v", err)
		}
		if len(got.Elem) != len(want.Elem) {
			t.Fatalf("REC_TAB direct bind has %%d records, want %%d", len(got.Elem), len(want.Elem))
		}
		for i := range want.Elem {
			if got.Elem[i].Num != want.Elem[i].Num || got.Elem[i].Txt != want.Elem[i].Txt {
				t.Errorf("REC_TAB[%%d] = {%%q,%%q}, want {%%q,%%q}", i,
					got.Elem[i].Num, got.Elem[i].Txt, want.Elem[i].Num, want.Elem[i].Txt)
			}
			if want.Elem[i].Dt != nil && (got.Elem[i].Dt == nil ||
				got.Elem[i].Dt.AsTime().Unix() != want.Elem[i].Dt.AsTime().Unix()) {
				t.Errorf("REC_TAB[%%d].Dt = %%v, want %%v", i, got.Elem[i].Dt, want.Elem[i].Dt)
			}
		}
	})

	t.Run("table_of_record_null_date", func(t *testing.T) {
		want := &Demo_OracallNest_RecTab{
			Elem: []*Demo_OracallNest_InnerR{{Num: "9", Txt: "nine"}},
		}
		var got Demo_OracallNest_RecTab
		if _, err := db.ExecContext(ctx,
			"BEGIN ORACALL_NEST.P_REC_TAB(:1, :2); END;",
			want, sql.Out{Dest: &got},
		); err != nil {
			t.Fatalf("P_REC_TAB(nil date): %%v", err)
		}
		if len(got.Elem) != 1 || got.Elem[0].Dt != nil {
			t.Errorf("P_REC_TAB(nil date) = %%v, want one element with nil Dt", got)
		}
	})

	t.Run("table_of_record_empty", func(t *testing.T) {
		want := &Demo_OracallNest_RecTab{}
		var got Demo_OracallNest_RecTab
		if _, err := db.ExecContext(ctx,
			"BEGIN ORACALL_NEST.P_REC_TAB(:1, :2); END;",
			want, sql.Out{Dest: &got},
		); err != nil {
			t.Fatalf("P_REC_TAB(empty): %%v", err)
		}
		if len(got.Elem) != 0 {
			t.Errorf("P_REC_TAB(empty) = %%v, want none", got)
		}
	})

	t.Run("record_nested", func(t *testing.T) {
		want := &Demo_OracallNest_OuterR{
			Id:    "9",
			Inner: &Demo_OracallNest_InnerR{Num: "10", Txt: "ten"},
			Nums:  []string{"11", "12"},
			Recs:  []*Demo_OracallNest_InnerR{{Num: "13", Txt: "thirteen"}},
		}
		var got Demo_OracallNest_OuterR
		if _, err := db.ExecContext(ctx,
			"BEGIN ORACALL_NEST.P_OUTER_R(:1, :2); END;",
			want, sql.Out{Dest: &got},
		); err != nil {
			if isOracleCode(err, 21602) {
				// ODPI-C cannot set an object-valued attribute of a PL/SQL
				// record: see GODROR.md (ORA-21602, oracle/odpi#186).
				t.Skipf("known godror/ODPI-C gap (ORA-21602): %%v", err)
			}
			t.Fatalf("P_OUTER_R: %%v", err)
		}
		if got.Id != want.Id || got.Inner == nil || got.Inner.Num != "10" ||
			!reflect.DeepEqual(got.Nums, want.Nums) ||
			len(got.Recs) != 1 || got.Recs[0].Txt != "thirteen" {
			t.Errorf("OUTER_R direct bind = {%%q, %%v, %%v, %%v}", got.Id, got.Inner, got.Nums, got.Recs)
		}
	})

	// The write side of a record-in-record is blocked by an ODPI-C bug
	// (ORA-21602, GODROR.md), but the generated Scan handles the shape.
	t.Run("record_nested_read", func(t *testing.T) {
		var got Demo_OracallNest_OuterR
		const qry = "DECLARE\n" +
			"  r ORACALL_NEST.OUTER_R;\n" +
			"BEGIN\n" +
			"  r.id := 5;\n" +
			"  r.inner.num := 6;\n" +
			"  r.inner.txt := 'six';\n" +
			"  r.nums(1) := 11;\n" +
			"  r.nums(2) := 12;\n" +
			"  r.recs(1).num := 13;\n" +
			"  r.recs(1).txt := 'thirteen';\n" +
			"  :1 := r;\n" +
			"END;"
		if _, err := db.ExecContext(ctx, qry, sql.Out{Dest: &got}); err != nil {
			t.Fatalf("OUTER_R OUT: %%v", err)
		}
		if got.Id != "5" || got.Inner == nil || got.Inner.Num != "6" || got.Inner.Txt != "six" {
			t.Errorf("OUTER_R scalar/record = %%v", got)
		}
		if !reflect.DeepEqual(got.Nums, []string{"11", "12"}) {
			t.Errorf("OUTER_R.Nums = %%v, want [11 12]", got.Nums)
		}
		if len(got.Recs) != 1 || got.Recs[0].Num != "13" || got.Recs[0].Txt != "thirteen" {
			t.Errorf("OUTER_R.Recs = %%+v, want one {13 thirteen}", got.Recs)
		}
	})

	// Direct approach for records containing records: no attribute is set on a
	// record-valued attribute; the generated OraBinds assembles the value in
	// the statement, binding the leaf record and the collections as objects.
	t.Run("record_nested_assembled", func(t *testing.T) {
		want := &Demo_OracallNest_OuterR{
			Id:    "9",
			Inner: &Demo_OracallNest_InnerR{Num: "10", Txt: "ten"},
			Nums:  []string{"11", "12"},
			Recs:  []*Demo_OracallNest_InnerR{{Num: "13", Txt: "thirteen"}},
		}
		var got Demo_OracallNest_OuterR
		if err := execAssembled(t, db, "ORACALL_NEST.OUTER_R",
			"ORACALL_NEST.P_OUTER_R", want, &got); err != nil {
			t.Fatalf("P_OUTER_R assembled: %%v", err)
		}
		if got.Id != want.Id || got.Inner == nil || got.Inner.Num != "10" ||
			got.Inner.Txt != "ten" || !reflect.DeepEqual(got.Nums, want.Nums) ||
			len(got.Recs) != 1 || got.Recs[0].Num != "13" || got.Recs[0].Txt != "thirteen" {
			t.Errorf("OUTER_R assembled round-trip = %%v, want %%v", got, want)
		}
	})

	t.Run("deep_record_assembled", func(t *testing.T) {
		want := &Demo_OracallNest_DeepR{
			Tag: "deep",
			O: &Demo_OracallNest_OuterR{
				Id:    "1",
				Inner: &Demo_OracallNest_InnerR{Num: "2", Txt: "two"},
				Nums:  []string{"3", "4"},
				Recs:  []*Demo_OracallNest_InnerR{{Num: "5", Txt: "five"}},
			},
		}
		var got Demo_OracallNest_DeepR
		if err := execAssembled(t, db, "ORACALL_NEST.DEEP_R",
			"ORACALL_NEST.P_DEEP_R", want, &got); err != nil {
			t.Fatalf("P_DEEP_R assembled: %%v", err)
		}
		if got.Tag != "deep" || got.O == nil || got.O.Id != "1" ||
			got.O.Inner == nil || got.O.Inner.Num != "2" || got.O.Inner.Txt != "two" ||
			!reflect.DeepEqual(got.O.Nums, []string{"3", "4"}) ||
			len(got.O.Recs) != 1 || got.O.Recs[0].Txt != "five" {
			t.Errorf("DEEP_R assembled round-trip = %%v", got)
		}
	})

	// Nil/empty nested pieces are skipped by OraBinds (the attribute stays NULL
	// in the declared local), so a record with only scalars must come back
	// with NULL nested attributes and empty collections.
	t.Run("record_nested_assembled_nulls", func(t *testing.T) {
		want := &Demo_OracallNest_OuterR{Id: "9"}
		var got Demo_OracallNest_OuterR
		if err := execAssembled(t, db, "ORACALL_NEST.OUTER_R",
			"ORACALL_NEST.P_OUTER_R", want, &got); err != nil {
			t.Fatalf("P_OUTER_R assembled(nulls): %%v", err)
		}
		if got.Id != "9" {
			t.Errorf("OUTER_R nulls Id = %%q, want 9", got.Id)
		}
		if got.Inner == nil {
			t.Logf("OUTER_R nulls: Inner came back NULL")
		} else if got.Inner.Num != "" || got.Inner.Txt != "" || got.Inner.Dt != nil {
			t.Errorf("OUTER_R nulls Inner = %%+v, want NULL or zero-valued", got.Inner)
		}
		if len(got.Nums) != 0 || len(got.Recs) != 0 {
			t.Errorf("OUTER_R nulls Nums/Recs = %%v/%%v, want none", got.Nums, got.Recs)
		}
	})

	t.Run("deep_record_assembled_nil_o", func(t *testing.T) {
		want := &Demo_OracallNest_DeepR{Tag: "d"}
		var got Demo_OracallNest_DeepR
		if err := execAssembled(t, db, "ORACALL_NEST.DEEP_R",
			"ORACALL_NEST.P_DEEP_R", want, &got); err != nil {
			t.Fatalf("P_DEEP_R assembled(nil O): %%v", err)
		}
		if got.Tag != "d" {
			t.Errorf("DEEP_R nil O Tag = %%q, want d", got.Tag)
		}
		if got.O != nil && (got.O.Id != "" ||
			(got.O.Inner != nil && (got.O.Inner.Num != "" || got.O.Inner.Txt != "" || got.O.Inner.Dt != nil)) ||
			len(got.O.Nums) != 0 || len(got.O.Recs) != 0) {
			t.Errorf("DEEP_R nil O = %%+v, want NULL or zero-valued", got.O)
		}
	})
}
`

// TestNestedBindE2E generates the protobuf structs with protoc-gen-go, appends
// the generated WriteObject/Scan converters, compiles the package and runs its
// round-trip test against the live ORACALL_NEST collections. It proves that the
// generated collection wrappers actually bind through godror's object API,
// including table-of-table and collection-of-record.
func TestNestedBindE2E(t *testing.T) {
	dsn := os.Getenv("ORACALL_DSN")
	if dsn == "" {
		dsn = os.Getenv("GODROR_TEST_DSN")
	}
	if dsn == "" {
		t.Skip("no DSN")
	}
	for _, tool := range []string{"buf"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not in PATH", tool)
		}
	}

	db, err := sql.Open("godror", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()

	execSQLScript(t, db, nestedPackageDDL)
	t.Cleanup(func() {
		if _, err := db.Exec("DROP PACKAGE " + nestedPackage); err != nil {
			t.Logf("drop %s: %v", nestedPackage, err)
		}
	})

	tt, err := objects.NewTypes(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	names, err := tt.Names(ctx, nestedPackage)
	if err != nil {
		t.Fatal(err)
	}

	dir, err := os.MkdirTemp(".", "nested_e2e_")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	pkg := filepath.Base(dir)

	var proto, conv bytes.Buffer
	if err = objects.WriteTypesProto(ctx, &proto, pkg,
		"github.com/tgulacsi/oracall/lib/objects/"+pkg, tt, names); err != nil {
		t.Fatal(err)
	}
	if err = objects.WriteOraConverters(ctx, &conv, pkg, tt, names); err != nil {
		t.Fatal(err)
	}

	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("nest.proto", proto.String())
	write("nest_ora.go", conv.String())
	write("bind_test.go", fmt.Sprintf(bindTestSource, pkg))
	write("buf.gen.yaml", `version: v2
plugins:
  - local: ["go", "tool", "protoc-gen-go"]
    out: .
    opt:
      - paths=source_relative
`)

	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
		t.Logf("%s %v:\n%s", name, args, out)
	}
	run("buf", "generate", "nest.proto")
	run("go", "test", ".", "-run", "TestBind|TestDirectBind", "-v", "-count=1")
}

// TestObjectCollectionSparseKeys pins the driver behaviour behind GODROR.md
// gap 5: SetItem creates arbitrary associative-array indexes, Indexes reports
// exactly those, and a pre-typed collection OUT preserves them through PL/SQL.
func TestObjectCollectionSparseKeys(t *testing.T) {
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
	t.Cleanup(func() {
		if _, err := db.Exec("DROP PACKAGE " + nestedPackage); err != nil {
			t.Logf("drop %s: %v", nestedPackage, err)
		}
	})

	// Object handles are connection-scoped: type, collection and statement must
	// use the same *sql.Conn (GODROR.md 2a).
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	ot, err := godror.GetObjectType(ctx, conn, nestedPackage+".NUM_TT")
	if err != nil {
		t.Fatalf("GetObjectType: %v", err)
	}
	defer ot.Close()

	coll, err := ot.NewCollection()
	if err != nil {
		t.Fatal(err)
	}
	defer coll.Close()

	var d godror.Data
	for _, kv := range []struct {
		key int
		val int64
	}{{5, 55}, {9, 99}} {
		if err := d.Set(kv.val); err != nil {
			t.Fatal(err)
		}
		if err := coll.SetItem(kv.key, &d); err != nil {
			t.Fatalf("SetItem(%d): %v", kv.key, err)
		}
	}
	want := []int{5, 9}
	if got := collectionIndexes(t, coll); !slices.Equal(got, want) {
		t.Fatalf("Indexes after SetItem = %v, want %v", got, want)
	}

	// OUT must be pre-typed: a zero *ObjectCollection panics (GODROR.md 4).
	outObj, err := ot.NewObject()
	if err != nil {
		t.Fatal(err)
	}
	defer outObj.Close()
	out := godror.ObjectCollection{Object: outObj}
	if _, err := conn.ExecContext(ctx, "BEGIN "+nestedPackage+".P_NUM_TT(:1, :2); END;",
		coll, sql.Out{Dest: &out},
	); err != nil {
		t.Fatalf("P_NUM_TT: %v", err)
	}
	if got := collectionIndexes(t, out); !slices.Equal(got, want) {
		t.Errorf("Indexes after round-trip = %v, want %v", got, want)
	}
	for _, kv := range []struct {
		key int
		val int64
	}{{5, 55}, {9, 99}} {
		v, err := out.Get(kv.key)
		if err != nil {
			t.Errorf("out.Get(%d): %v", kv.key, err)
			continue
		}
		if s, ok := v.([]byte); !ok || string(s) != fmt.Sprint(kv.val) {
			t.Errorf("out[%d] = %v (%T), want %d", kv.key, v, v, kv.val)
		}
	}

	// Deletion keeps the remaining indexes, so the sparse shape is stable.
	trimmed, err := ot.NewCollection()
	if err != nil {
		t.Fatal(err)
	}
	defer trimmed.Close()
	for i := int64(1); i <= 3; i++ {
		if err := d.Set(i); err != nil {
			t.Fatal(err)
		}
		if err := trimmed.AppendData(&d); err != nil {
			t.Fatal(err)
		}
	}
	if err := trimmed.Delete(1); err != nil {
		t.Fatalf("Delete(1): %v", err)
	}
	if got, want := collectionIndexes(t, trimmed), []int{0, 2}; !slices.Equal(got, want) {
		t.Errorf("Indexes after append 3/delete 1 = %v, want %v", got, want)
	}
}

// collectionIndexes returns the collection's existing indexes.
func collectionIndexes(t *testing.T, coll godror.ObjectCollection) []int {
	t.Helper()
	var indexes []int
	for i, err := range coll.Indexes() {
		if err != nil {
			t.Fatalf("Indexes: %v", err)
		}
		indexes = append(indexes, i)
	}
	return indexes
}
