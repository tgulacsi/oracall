// Copyright 2026 Tamás Gulácsi. All rights reserved.
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package objects_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strings"
	"testing"

	_ "github.com/godror/godror"
	oracall "github.com/tgulacsi/oracall/lib"
	"github.com/tgulacsi/oracall/lib/objects"
)

// nestedPackage is a package-level fixture exercising every nested object
// shape the generator is expected to handle:
//
//   - NUM_TT        table of a scalar (NUMBER),
//   - INNER_R       record of scalars,
//   - REC_TAB       table of a record,
//   - OUTER_R       record containing a record, a table of scalars and a
//     table of records,
//   - DEEP_R        record containing a record containing a record,
//   - NUM_TT_TT     table of a table,
//   - OUTER_TAB     table of a record which itself nests a record and tables.
//
// Table-of-table is only used as a top-level procedure argument (and in the
// metadata assertions below): generically nesting it inside a record hits the
// known one-dimension collapse of Type.GenProto, which has no wrapper message
// to reference (see PLAN.md 2.3a). It is therefore documented, not generated.
const nestedPackage = "ORACALL_NEST"

// nestedPackageDDL creates the package. Every nested type is declared before
// it is used, as PL/SQL requires. Each statement is separated by a line with
// only "/", following testdata/stub/stub.sql.
const nestedPackageDDL = `CREATE OR REPLACE PACKAGE ORACALL_NEST AS
  TYPE num_tt IS TABLE OF NUMBER INDEX BY PLS_INTEGER;

  TYPE inner_r IS RECORD (
    num NUMBER,
    txt VARCHAR2(100),
    dt  DATE
  );
  TYPE rec_tab IS TABLE OF inner_r INDEX BY PLS_INTEGER;

  TYPE outer_r IS RECORD (
    id    NUMBER,
    inner inner_r,
    nums  num_tt,
    recs  rec_tab
  );
  TYPE deep_r IS RECORD (
    tag VARCHAR2(10),
    o   outer_r
  );

  TYPE num_tt_tt IS TABLE OF num_tt INDEX BY PLS_INTEGER;
  TYPE outer_tab IS TABLE OF outer_r INDEX BY PLS_INTEGER;

  PROCEDURE p_scalar(num IN NUMBER, outnum OUT NUMBER);
  PROCEDURE p_num_tt(nums IN num_tt, outnums OUT num_tt);
  PROCEDURE p_inner_r(rec IN inner_r, txt OUT VARCHAR2);
  PROCEDURE p_rec_tab(recs IN rec_tab, outrecs OUT rec_tab);
  PROCEDURE p_num_tt_tt(tabs IN num_tt_tt, outtabs OUT num_tt_tt);
  PROCEDURE p_outer_r(rec IN outer_r, outr OUT outer_r);
  PROCEDURE p_deep_r(rec IN deep_r, outr OUT deep_r);
END ORACALL_NEST;
/

CREATE OR REPLACE PACKAGE BODY ORACALL_NEST AS
  PROCEDURE p_scalar(num IN NUMBER, outnum OUT NUMBER) IS
  BEGIN
    outnum := num;
  END p_scalar;

  PROCEDURE p_num_tt(nums IN num_tt, outnums OUT num_tt) IS
  BEGIN
    outnums := nums;
  END p_num_tt;

  PROCEDURE p_inner_r(rec IN inner_r, txt OUT VARCHAR2) IS
  BEGIN
    txt := rec.txt;
  END p_inner_r;

  PROCEDURE p_rec_tab(recs IN rec_tab, outrecs OUT rec_tab) IS
  BEGIN
    outrecs := recs;
  END p_rec_tab;

  PROCEDURE p_num_tt_tt(tabs IN num_tt_tt, outtabs OUT num_tt_tt) IS
  BEGIN
    outtabs := tabs;
  END p_num_tt_tt;

  PROCEDURE p_outer_r(rec IN outer_r, outr OUT outer_r) IS
  BEGIN
    outr := rec;
  END p_outer_r;

  PROCEDURE p_deep_r(rec IN deep_r, outr OUT deep_r) IS
  BEGIN
    outr := rec;
  END p_deep_r;
END ORACALL_NEST;
`

// nestedTypeNames are the fixture's PL/SQL types in declaration order.
var nestedTypeNames = []string{
	"NUM_TT",
	"INNER_R",
	"REC_TAB",
	"OUTER_R",
	"DEEP_R",
	"NUM_TT_TT",
	"OUTER_TAB",
}

// TestNestedObjectGeneration installs ORACALL_NEST on a live schema and checks
// that the metadata layer resolves, and the generators emit, every supported
// nested object shape.
func TestNestedObjectGeneration(t *testing.T) {
	db, err := sql.Open("godror", stubDSN(t))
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

	var owner string
	if err := db.QueryRowContext(ctx,
		`SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') FROM DUAL`,
	).Scan(&owner); err != nil {
		t.Fatalf("current schema: %v", err)
	}

	tt, types := objectsForNestedPackage(t, ctx, db, owner)

	t.Run("metadata", func(t *testing.T) {
		checkNestedMetadata(t, types, owner)
	})
	t.Run("package", func(t *testing.T) {
		checkNestedPackage(t, ctx, tt, db)
	})
	t.Run("protobuf", func(t *testing.T) {
		checkNestedProtobuf(t, ctx, types)
	})
	t.Run("go", func(t *testing.T) {
		checkNestedGo(t, ctx, types)
	})
	t.Run("service", func(t *testing.T) {
		checkNestedService(t, ctx, tt, db, types)
	})
}

// execSQLScript runs every "/"-separated statement of script.
func execSQLScript(t *testing.T, db *sql.DB, script string) {
	t.Helper()
	for _, stmt := range strings.Split(script, "\n/\n") {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" {
			continue
		}
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("install fixture: %v\n%s", err, stmt)
		}
	}
}

// objectsForNestedPackage resolves the fixture and asserts that the catalog
// listing (Names) and the direct lookups (Get) agree on all nested types.
func objectsForNestedPackage(t *testing.T, ctx context.Context, db *sql.DB, owner string) (*objects.Types, map[string]*objects.Type) {
	t.Helper()
	tt, err := objects.NewTypes(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	names, err := tt.Names(ctx, nestedPackage)
	if err != nil {
		t.Fatalf("Names(%s): %v", nestedPackage, err)
	}
	t.Logf("types in %s: %v", nestedPackage, names)

	wantNames := make([]string, len(nestedTypeNames))
	for i, nm := range nestedTypeNames {
		wantNames[i] = owner + "." + nestedPackage + "." + nm
	}
	slices.Sort(names)
	slices.Sort(wantNames)
	if !slices.Equal(names, wantNames) {
		t.Errorf("Names(%s) = %v, want %v", nestedPackage, names, wantNames)
	}

	types := make(map[string]*objects.Type, len(nestedTypeNames))
	for _, nm := range nestedTypeNames {
		x, err := tt.Get(ctx, nestedPackage+"."+nm)
		if err != nil {
			t.Fatalf("Get(%s.%s): %v", nestedPackage, nm, err)
		}
		types[nm] = x
	}
	return tt, types
}

func checkNestedMetadata(t *testing.T, types map[string]*objects.Type, owner string) {
	t.Helper()

	cases := []struct {
		name      string
		shape     objects.Shape
		isColl    bool
		elemShape objects.Shape
		elemColl  bool
		fields    []string
	}{
		{name: "NUM_TT", shape: objects.ShapeCollection, isColl: true, elemShape: objects.ShapeSimple},
		{name: "INNER_R", shape: objects.ShapeRecord, fields: []string{"NUM", "TXT", "DT"}},
		{name: "REC_TAB", shape: objects.ShapeCollection, isColl: true, elemShape: objects.ShapeRecord},
		{name: "OUTER_R", shape: objects.ShapeRecord, fields: []string{"ID", "INNER", "NUMS", "RECS"}},
		{name: "DEEP_R", shape: objects.ShapeRecord, fields: []string{"TAG", "O"}},
		{name: "NUM_TT_TT", shape: objects.ShapeCollection, isColl: true, elemShape: objects.ShapeCollection, elemColl: true},
		{name: "OUTER_TAB", shape: objects.ShapeCollection, isColl: true, elemShape: objects.ShapeRecord},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			x := types[tc.name]
			if x == nil {
				t.Fatalf("%s: not resolved", tc.name)
			}
			if got := x.ShapeOf(); got != tc.shape {
				t.Errorf("ShapeOf() = %v, want %v", got, tc.shape)
			}
			if got := x.IsColl(); got != tc.isColl {
				t.Errorf("IsColl() = %t, want %t", got, tc.isColl)
			}
			wantName := owner + "." + nestedPackage + "." + tc.name
			if got := x.ObjectTypeName(); got != wantName {
				t.Errorf("ObjectTypeName() = %q, want %q", got, wantName)
			}
			if err := x.ValidateObjectShape(); err != nil {
				t.Errorf("ValidateObjectShape() = %v, want nil", err)
			}
			if tc.isColl {
				if !x.HasIntegerIndex() {
					t.Errorf("HasIntegerIndex() = false, INDEX BY %q", x.IndexBy)
				}
				if x.Elem == nil {
					t.Fatalf("collection %s has no element type", tc.name)
				}
				if got := x.Elem.ShapeOf(); got != tc.elemShape {
					t.Errorf("Elem.ShapeOf() = %v, want %v", got, tc.elemShape)
				}
				if got := x.Elem.IsColl(); got != tc.elemColl {
					t.Errorf("Elem.IsColl() = %t, want %t", got, tc.elemColl)
				}
				return
			}
			if got := nestedArgNames(x); !slices.Equal(got, tc.fields) {
				t.Errorf("record fields = %v, want %v", got, tc.fields)
			}
		})
	}

	// Concrete leaf shapes, so a flattened resolution fails loudly.
	if got := types["NUM_TT"].Elem.Name; got != "NUMBER" {
		t.Errorf("NUM_TT element = %q, want NUMBER", got)
	}
	if got := types["REC_TAB"].Elem; got == nil || got.Name != "INNER_R" || len(got.Arguments) != 3 {
		t.Errorf("REC_TAB element = %+v, want INNER_R with 3 fields", got)
	}
	if tt := types["NUM_TT_TT"]; tt.Elem == nil || !tt.Elem.IsColl() || tt.Elem.Elem == nil || tt.Elem.Elem.Name != "NUMBER" {
		t.Errorf("NUM_TT_TT should be a table of NUM_TT (table of NUMBER), got %+v", tt)
	}
	if tab := types["OUTER_TAB"]; tab.Elem == nil || len(tab.Elem.Arguments) != 4 {
		t.Errorf("OUTER_TAB element = %+v, want OUTER_R with 4 fields", tab.Elem)
	}

	// Record in record in record: DEEP_R.O is OUTER_R, which nests INNER_R.
	outer := types["OUTER_R"]
	deepO := nestedField(t, types["DEEP_R"], "O")
	if got := deepO.ShapeOf(); got != objects.ShapeRecord {
		t.Errorf("DEEP_R.O ShapeOf() = %v, want record", got)
	}
	deepOInner := nestedField(t, deepO, "INNER")
	if got := deepOInner.ShapeOf(); got != objects.ShapeRecord {
		t.Errorf("DEEP_R.O.INNER ShapeOf() = %v, want record", got)
	}
	if got := nestedArgNames(deepOInner); !slices.Equal(got, []string{"NUM", "TXT", "DT"}) {
		t.Errorf("DEEP_R.O.INNER fields = %v", got)
	}

	// Collection inside a record, both scalar- and record-typed elements.
	if got := nestedField(t, outer, "NUMS"); !got.IsColl() || got.Elem == nil || got.Elem.Name != "NUMBER" {
		t.Errorf("OUTER_R.NUMS = %+v, want collection of NUMBER", got)
	}
	if got := nestedField(t, outer, "RECS"); !got.IsColl() || got.Elem == nil || got.Elem.Name != "INNER_R" {
		t.Errorf("OUTER_R.RECS = %+v, want collection of INNER_R", got)
	}

	// The legacy shim surface deliberately rejects these shapes; the object
	// path must keep accepting them.
	if err := outer.ValidateShape(); err == nil {
		t.Error("ValidateShape(OUTER_R) = nil, want the legacy surface to reject nested shapes")
	}
	if err := types["NUM_TT_TT"].ValidateShape(); err == nil {
		t.Error("ValidateShape(NUM_TT_TT) = nil, want the legacy surface to reject array of array")
	}
}

// checkNestedPackage asserts that USER_ARGUMENTS is resolved into the expected
// procedure signatures, including the nested collection shapes.
func checkNestedPackage(t *testing.T, ctx context.Context, tt *objects.Types, db *sql.DB) {
	t.Helper()

	P, err := tt.NewPackage(ctx, db, nestedPackage)
	if err != nil {
		t.Fatalf("NewPackage(%s): %v", nestedPackage, err)
	}
	if got, want := len(P.Funcs), len(nestedTypeNames); got != want {
		t.Errorf("NewPackage(%s) funcs = %d, want %d", nestedPackage, got, want)
	}
	funcs := make(map[string]objects.Function, len(P.Funcs))
	for _, f := range P.Funcs {
		funcs[f.Name] = f
	}

	type argWant struct {
		name   string
		in     bool
		out    bool
		shape  objects.Shape
		elem   objects.Shape
		collIn bool // element is itself a collection
	}
	cases := map[string][]argWant{
		"P_SCALAR": {
			{name: "NUM", in: true, shape: objects.ShapeSimple},
			{name: "OUTNUM", out: true, shape: objects.ShapeSimple},
		},
		"P_NUM_TT": {
			{name: "NUMS", in: true, shape: objects.ShapeCollection, elem: objects.ShapeSimple},
			{name: "OUTNUMS", out: true, shape: objects.ShapeCollection, elem: objects.ShapeSimple},
		},
		"P_INNER_R": {
			{name: "REC", in: true, shape: objects.ShapeRecord},
			{name: "TXT", out: true, shape: objects.ShapeSimple},
		},
		"P_REC_TAB": {
			{name: "RECS", in: true, shape: objects.ShapeCollection, elem: objects.ShapeRecord},
			{name: "OUTRECS", out: true, shape: objects.ShapeCollection, elem: objects.ShapeRecord},
		},
		"P_NUM_TT_TT": {
			{name: "TABS", in: true, shape: objects.ShapeCollection, elem: objects.ShapeCollection, collIn: true},
			{name: "OUTTABS", out: true, shape: objects.ShapeCollection, elem: objects.ShapeCollection, collIn: true},
		},
		"P_OUTER_R": {
			{name: "REC", in: true, shape: objects.ShapeRecord},
			{name: "OUTR", out: true, shape: objects.ShapeRecord},
		},
		"P_DEEP_R": {
			{name: "REC", in: true, shape: objects.ShapeRecord},
			{name: "OUTR", out: true, shape: objects.ShapeRecord},
		},
	}

	for fn, wants := range cases {
		t.Run(fn, func(t *testing.T) {
			f, ok := funcs[fn]
			if !ok {
				t.Fatalf("%s not found in %v", fn, funcNames(P.Funcs))
			}
			if got, want := len(f.Arguments), len(wants); got != want {
				t.Fatalf("%s: %d arguments, want %d", fn, got, want)
			}
			for i, want := range wants {
				a := f.Arguments[i]
				if got := a.Name; got != want.name {
					t.Errorf("arg %d name = %q, want %q", i, got, want.name)
				}
				if got := a.InOut.IsIn(); got != want.in {
					t.Errorf("%s.%s IsIn() = %t, want %t", fn, a.Name, got, want.in)
				}
				if got := a.InOut.IsOut(); got != want.out {
					t.Errorf("%s.%s IsOut() = %t, want %t", fn, a.Name, got, want.out)
				}
				if a.Type == nil {
					t.Fatalf("%s.%s: nil type", fn, a.Name)
				}
				if got := a.Type.ShapeOf(); got != want.shape {
					t.Errorf("%s.%s ShapeOf() = %v, want %v", fn, a.Name, got, want.shape)
				}
				if err := a.Type.ValidateObjectShape(); err != nil {
					t.Errorf("%s.%s ValidateObjectShape() = %v", fn, a.Name, err)
				}
				if want.shape != objects.ShapeCollection {
					continue
				}
				if a.Type.Elem == nil {
					t.Fatalf("%s.%s: collection without element", fn, a.Name)
				}
				if got := a.Type.Elem.ShapeOf(); got != want.elem {
					t.Errorf("%s.%s Elem.ShapeOf() = %v, want %v", fn, a.Name, got, want.elem)
				}
				if got := a.Type.Elem.IsColl(); got != want.collIn {
					t.Errorf("%s.%s Elem.IsColl() = %t, want %t", fn, a.Name, got, want.collIn)
				}
			}
		})
	}

	// The argument types must resolve to the full nested shapes, not a
	// flattened one-level view.
	if got := funcs["P_OUTER_R"].Arguments[0].Type; got == nil || len(got.Arguments) != 4 {
		t.Errorf("P_OUTER_R.REC = %+v, want the 4-field OUTER_R record", got)
	}
	if got := funcs["P_NUM_TT_TT"].Arguments[0].Type; got == nil || got.Elem == nil || !got.Elem.IsColl() {
		t.Errorf("P_NUM_TT_TT.TABS should be a table of a table")
	}
}

// checkNestedProtobuf asserts the generated message for the nested records.
func checkNestedProtobuf(t *testing.T, ctx context.Context, types map[string]*objects.Type) {
	t.Helper()

	inner, outer, deep := types["INNER_R"], types["OUTER_R"], types["DEEP_R"]
	innerMsg, outerMsg, deepMsg := inner.ProtoMessageName(), outer.ProtoMessageName(), deep.ProtoMessageName()

	var buf bytes.Buffer
	for _, nm := range nestedTypeNames {
		if err := types[nm].WriteProtobufMessageType(ctx, &buf); err != nil {
			t.Fatalf("WriteProtobufMessageType(%s): %v", nm, err)
		}
	}
	got := buf.String()

	// INNER_R: a record of scalars.
	checkContains(t, got, "message "+innerMsg+" {")
	checkContains(t, got, `(oracall_object_type) = "`+inner.ObjectTypeName()+`";`)
	checkContains(t, got, "string num = 1")
	checkContains(t, got, "string txt = 2")
	checkContains(t, got, "google.protobuf.Timestamp dt = 3")

	// OUTER_R: nested record, collection of scalars, collection of records.
	checkContains(t, got, "message "+outerMsg+" {")
	checkContains(t, got, `(oracall_object_type) = "`+outer.ObjectTypeName()+`";`)
	checkContains(t, got, innerMsg+" inner = 2")
	checkContains(t, got, "repeated string nums = 3")
	checkContains(t, got, "repeated "+innerMsg+" recs = 4")

	// DEEP_R: a record containing OUTER_R.
	checkContains(t, got, "message "+deepMsg+" {")
	checkContains(t, got, "string tag = 1")
	checkContains(t, got, outerMsg+" o = 2")

	// A pure collection generates a wrapper message: the object-type option
	// plus a single repeated field carrying the elements. NUM_TT is a table of
	// NUMBER, so its element field is a repeated string annotated with the
	// element's Oracle type.
	checkContains(t, got, "message "+types["NUM_TT"].ProtoMessageName()+" {")
	checkContains(t, got, "repeated string elem = 1 [(oracall_field_type) = \"NUMBER\"];")
	// A table of records wraps its record elements.
	checkContains(t, got, "repeated "+innerMsg+" elem = 1 [(oracall_field_type) = \""+types["REC_TAB"].Elem.OraType()+"\"];")
	// A table of tables references the element collection's wrapper message
	// instead of collapsing to the scalar (the one-dimension collapse is
	// fixed; see PLAN.md 2.3a).
	checkContains(t, got, "message "+types["NUM_TT_TT"].ProtoMessageName()+" {")
	checkContains(t, got, "repeated "+types["NUM_TT"].ProtoMessageName()+" elem = 1 [(oracall_field_type) = \""+types["NUM_TT_TT"].Elem.OraType()+"\"];")
	if err := types["NUM_TT"].WriteProtobufMessageType(ctx, &bytes.Buffer{}); err != nil {
		t.Errorf("WriteProtobufMessageType(NUM_TT): %v", err)
	}
}

// checkNestedGo asserts the WriteObject/Scan bodies for the nested shapes and
// that the concatenated output is syntactically valid Go.
func checkNestedGo(t *testing.T, ctx context.Context, types map[string]*objects.Type) {
	t.Helper()

	var buf bytes.Buffer
	for _, nm := range nestedTypeNames {
		if err := types[nm].WriteOraToFrom(ctx, &buf); err != nil {
			t.Fatalf("WriteOraToFrom(%s): %v", nm, err)
		}
	}
	got := buf.String()

	innerMsg := types["INNER_R"].ProtoMessageName()
	outerMsg := types["OUTER_R"].ProtoMessageName()
	deepMsg := types["DEEP_R"].ProtoMessageName()

	checkContains(t, got,
		fmt.Sprintf("func (x %s) WriteObject(o *godror.Object) error {", outerMsg),
		fmt.Sprintf("func (x *%s) Scan(v any) error {", outerMsg),
		// nested record (record in record)
		"if sub := x.GetInner(); sub != nil {",
		"subObj, err := attr.ObjectType.NewObject()",
		"if err = sub.WriteObject(subObj); err != nil",
		// collection of scalars inside a record
		"if items := x.GetNums(); len(items) > 0 {",
		"coll, err := attr.ObjectType.NewCollection()",
		"if err := coll.AppendData(&d); err != nil",
		// collection of records inside a record
		"if items := x.GetRecs(); len(items) > 0 {",
		"elemObj, err := attr.ObjectType.CollectionOf.NewObject()",
		"if err = item.WriteObject(elemObj); err != nil",
		// read path: nested record
		"x.Inner = new("+innerMsg+")",
		"x.Inner.Scan(subObj)",
		// read path: collection of scalars and of records
		"x.Nums = append(x.Nums, string(itemData.GetBytes()))",
		"elem := new("+innerMsg+")",
		"elem.Scan(subObj)",
		"x.Recs = append(x.Recs, elem)",
	)
	for _, msg := range []string{outerMsg, deepMsg} {
		checkContains(t, got, fmt.Sprintf("func (x %s) WriteObject(o *godror.Object) error {", msg))
		checkContains(t, got, fmt.Sprintf("func (x *%s) Scan(v any) error {", msg))
	}
	// record in record in record
	checkContains(t, got,
		"x.O = new("+outerMsg+")",
		"x.O.Scan(subObj)",
	)

	// Every composite type names its Oracle type, so the generated value
	// satisfies godror's ObjectTypeNamer and can be bound directly.
	checkContains(t, got,
		"func (x "+innerMsg+") ObjectTypeName() string { return \""+types["INNER_R"].QualifiedName()+"\" }",
		"func (x "+types["REC_TAB"].ProtoMessageName()+") ObjectTypeName() string { return \""+types["REC_TAB"].QualifiedName()+"\" }",
		"func (x "+types["NUM_TT_TT"].ProtoMessageName()+") ObjectTypeName() string { return \""+types["NUM_TT_TT"].QualifiedName()+"\" }",
	)

	// Records that contain records generate OraBinds: the record is assembled
	// field by field in the caller's PL/SQL block, because ODPI-C cannot set a
	// record-valued attribute (ORA-21602, GODROR.md).
	checkContains(t, got,
		"func (x *"+outerMsg+") OraBinds(prefix string, args []any) (stmts []string, binds []any) {",
		// scalar, leaf record and collections are bound directly
		`add("ID", x.GetId())`,
		`add("INNER", sub)`,
		"add(\"NUMS\", &"+types["NUM_TT"].ProtoMessageName()+"{Elem: items})",
		"add(\"RECS\", &"+types["REC_TAB"].ProtoMessageName()+"{Elem: items})",
		// deeper records recurse instead of binding the sub-record whole
		`subStmts, subBinds := sub.OraBinds(prefix+".O", merged)`,
	)

	// Collection wrappers: real bodies, not no-ops. The wrapper's repeated
	// Elem field is appended into / read from the collection object.
	numTtMsg := types["NUM_TT"].ProtoMessageName()
	checkContains(t, got,
		// write path: scalar elements and record/collection element objects
		"coll := o.Collection()",
		"if err := coll.AppendData(&data); err != nil { return err }",
		"elemObj, err := o.ObjectType.CollectionOf.NewObject()",
		"if err = coll.AppendObject(elemObj); err != nil { return err }",
		// read path: iterate the collection
		"for i, err := coll.First(); err == nil; i, err = coll.Next(i) {",
		"if err := coll.GetItem(&data, i); err != nil { return err }",
		"x.Elem = append(x.Elem, string(data.GetBytes()))",
		"elem := new("+innerMsg+")",
		"x.Elem = append(x.Elem, elem)",
		// table of table: the element is the inner collection wrapper
		"elem := new("+numTtMsg+")",
	)
	// A collection wrapper must not be generated as an empty body.
	if strings.Contains(got, "func (x "+numTtMsg+") WriteObject(o *godror.Object) error {\n\tvar data godror.Data\n\treturn nil\n}") {
		t.Errorf("NUM_TT wrapper WriteObject is still a no-op")
	}

	// An Oracle NULL DATE scans as nil (pointer field), not as the zero time.
	checkContains(t, got,
		"if data.IsNull() { x.Dt = nil } else { x.Dt = timestamppb.New(data.GetTime()) }",
	)

	src := `package nested

import (
	"fmt"

	"github.com/godror/godror"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	_ = fmt.Sprintf
	_ = timestamppb.New
)
` + got
	if _, err := parser.ParseFile(token.NewFileSet(), "nested_ora.go", src, parser.AllErrors); err != nil {
		t.Errorf("generated Go does not parse: %v\n%s", err, src)
	}
}

// checkNestedService asserts the package-level proto shapes, including the
// top-level table-of-table argument.
func checkNestedService(t *testing.T, ctx context.Context, tt *objects.Types, db *sql.DB, types map[string]*objects.Type) {
	t.Helper()

	P, err := tt.NewPackage(ctx, db, nestedPackage)
	if err != nil {
		t.Fatalf("NewPackage(%s): %v", nestedPackage, err)
	}
	svc := P.GenProto()
	if got, want := len(svc.RPCs), len(nestedTypeNames); got != want {
		t.Errorf("service %s has %d RPCs, want %d", svc.Name, got, want)
	}
	rpcIdx := make(map[string]int, len(svc.RPCs))
	for i, r := range svc.RPCs {
		rpcIdx[r.Name] = i
	}
	rpc := func(fn string) *objects.ProtoRPC {
		t.Helper()
		key := oracall.CamelCase(nestedPackage) + "_" + oracall.CamelCase(fn)
		i, ok := rpcIdx[key]
		if !ok {
			t.Fatalf("RPC %q not found in %v", key, slices.Sorted(maps.Keys(rpcIdx)))
		}
		return &svc.RPCs[i]
	}

	innerMsg := types["INNER_R"].ProtoMessageName()
	outerMsg := types["OUTER_R"].ProtoMessageName()
	deepMsg := types["DEEP_R"].ProtoMessageName()

	// scalar
	num := protoField(t, &rpc("P_SCALAR").Input, "Num")
	if num.Repeated || num.Optional || num.Type.Simple != "string" || num.Number != 1 {
		t.Errorf("P_SCALAR.Num = %+v, want non-repeated string field 1", num)
	}

	// table of scalar
	nums := protoField(t, &rpc("P_NUM_TT").Input, "Nums")
	if !nums.Repeated || nums.Type.Simple != "string" {
		t.Errorf("P_NUM_TT.Nums = %+v, want repeated string", nums)
	}

	// record
	rec := protoField(t, &rpc("P_INNER_R").Input, "Rec")
	if rec.Repeated || rec.Type.Message == nil || rec.Type.Message.Name != innerMsg {
		t.Errorf("P_INNER_R.Rec = %+v, want message %s", rec, innerMsg)
	}
	if got := rec.Extensions; len(got) == 0 || got[0].Value != types["INNER_R"].ObjectTypeName() {
		t.Errorf("P_INNER_R.Rec extension = %+v, want %q", got, types["INNER_R"].ObjectTypeName())
	}

	// table of record
	recs := protoField(t, &rpc("P_REC_TAB").Input, "Recs")
	if !recs.Repeated || recs.Type.Message == nil || recs.Type.Message.Name != innerMsg {
		t.Errorf("P_REC_TAB.Recs = %+v, want repeated message %s", recs, innerMsg)
	}

	// table of table: the element collection's wrapper message, so both
	// dimensions survive (the one-dimension collapse is fixed; see PLAN.md
	// 2.3a). This assertion replaces the old "documented collapse".
	tabs := protoField(t, &rpc("P_NUM_TT_TT").Input, "Tabs")
	if !tabs.Repeated || tabs.Type.Simple != "" || tabs.Type.Message == nil ||
		tabs.Type.Message.Name != types["NUM_TT"].ProtoMessageName() {
		t.Errorf("P_NUM_TT_TT.Tabs = %+v, want repeated wrapper message %s",
			tabs, types["NUM_TT"].ProtoMessageName())
	}
	if f := protoField(t, tabs.Type.Message, "Elem"); !f.Repeated || f.Type.Simple != "string" {
		t.Errorf("NUM_TT wrapper element = %+v, want repeated string", f)
	}

	// record in record
	outerRec := protoField(t, &rpc("P_OUTER_R").Input, "Rec")
	if outerRec.Type.Message == nil || outerRec.Type.Message.Name != outerMsg {
		t.Fatalf("P_OUTER_R.Rec = %+v, want message %s", outerRec, outerMsg)
	}
	inner := protoField(t, outerRec.Type.Message, "Inner")
	if inner.Type.Message == nil || inner.Type.Message.Name != innerMsg {
		t.Errorf("OUTER_R.Inner = %+v, want message %s", inner, innerMsg)
	}
	if f := protoField(t, outerRec.Type.Message, "Nums"); !f.Repeated || f.Type.Simple != "string" {
		t.Errorf("OUTER_R.Nums = %+v, want repeated string", f)
	}
	if f := protoField(t, outerRec.Type.Message, "Recs"); !f.Repeated || f.Type.Message == nil || f.Type.Message.Name != innerMsg {
		t.Errorf("OUTER_R.Recs = %+v, want repeated message %s", f, innerMsg)
	}

	// record in record in record
	deepRec := protoField(t, &rpc("P_DEEP_R").Input, "Rec")
	if deepRec.Type.Message == nil || deepRec.Type.Message.Name != deepMsg {
		t.Fatalf("P_DEEP_R.Rec = %+v, want message %s", deepRec, deepMsg)
	}
	deepO := protoField(t, deepRec.Type.Message, "O")
	if deepO.Type.Message == nil || deepO.Type.Message.Name != outerMsg {
		t.Fatalf("DEEP_R.O = %+v, want message %s", deepO, outerMsg)
	}
	if f := protoField(t, deepO.Type.Message, "Inner"); f.Type.Message == nil || f.Type.Message.Name != innerMsg {
		t.Errorf("DEEP_R.O.Inner = %+v, want message %s", f, innerMsg)
	}
}

// nestedField returns the type of the record field name (case-insensitive).
func nestedField(t *testing.T, x *objects.Type, name string) *objects.Type {
	t.Helper()
	for _, a := range x.Arguments {
		if strings.EqualFold(a.Name, name) {
			if a.Type == nil {
				t.Fatalf("%s.%s: nil field type", x.Name, a.Name)
			}
			return a.Type
		}
	}
	t.Fatalf("%s: no field %q (have %v)", x.Name, name, nestedArgNames(x))
	return nil
}

func nestedArgNames(x *objects.Type) []string {
	names := make([]string, len(x.Arguments))
	for i, a := range x.Arguments {
		names[i] = a.Name
	}
	return names
}

func funcNames(funcs []objects.Function) []string {
	names := make([]string, len(funcs))
	for i, f := range funcs {
		names[i] = f.Name
	}
	return names
}

func protoField(t *testing.T, m *objects.ProtoMessage, name string) objects.ProtoField {
	t.Helper()
	for _, f := range m.Fields {
		if strings.EqualFold(f.Name, name) {
			return f
		}
	}
	names := make([]string, len(m.Fields))
	for i, f := range m.Fields {
		names[i] = f.Name
	}
	t.Fatalf("message %s: no field %q (have %v)", m.Name, name, names)
	return objects.ProtoField{}
}

func checkContains(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q; got:\n%s", want, got)
		}
	}
}
