// Copyright 2026 Tamás Gulácsi. All rights reserved.
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package objects_test

import (
	"strings"
	"testing"

	"github.com/tgulacsi/oracall/lib/objects"
)

func simpleType(name string) *objects.Type { return &objects.Type{Name: name} }

func recordType(owner, pkg, name string, args ...objects.Argument) *objects.Type {
	return &objects.Type{Owner: owner, Package: pkg, Name: name, Arguments: args}
}

func collType(name string, elem *objects.Type) *objects.Type {
	return &objects.Type{Name: name, TypeCode: "COLLECTION", Elem: elem}
}

func TestTypeShapes(t *testing.T) {
	for _, tc := range []struct {
		name string
		typ  *objects.Type
		want objects.Shape
	}{
		{"simple", simpleType("NUMBER"), objects.ShapeSimple},
		{"record", recordType("O", "P", "R", objects.Argument{Name: "N", Type: simpleType("NUMBER")}), objects.ShapeRecord},
		{"collection", collType("C", simpleType("NUMBER")), objects.ShapeCollection},
		{"unknown", &objects.Type{}, objects.ShapeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.typ.ShapeOf(); got != tc.want {
				t.Errorf("ShapeOf() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestQualifiedName(t *testing.T) {
	for _, tc := range []struct {
		typ  *objects.Type
		want string
	}{
		{&objects.Type{Owner: "BRUNO", Package: "PKG", Name: "REC"}, "BRUNO.PKG.REC"},
		{&objects.Type{Owner: "BRUNO", Name: "REC"}, "BRUNO.REC"},
		{&objects.Type{Name: "NUMBER"}, "NUMBER"},
		{&objects.Type{}, ""},
	} {
		if got := tc.typ.QualifiedName(); got != tc.want {
			t.Errorf("QualifiedName() = %q, want %q", got, tc.want)
		}
	}
}

func TestGoTypeNameFromQualified(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"BRUNO.PKG.REC_TYP", "BrunoPkgRecTyp"},
		{"BRUNO.REC", "BrunoRec"},
		{"123ABC", "T123abc"},
		{"", ""},
	} {
		if got := objects.GoTypeNameFromQualified(tc.in); got != tc.want {
			t.Errorf("GoTypeNameFromQualified(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTypeRegistry(t *testing.T) {
	r := objects.NewTypeRegistry()
	a := r.NameOf("BRUNO.PKG.REC_TYP")
	if again := r.NameOf("BRUNO.PKG.REC_TYP"); again != a {
		t.Errorf("shared type not deduplicated: %q != %q", a, again)
	}
	// "A.B" and "A_B" sanitize to the same base, so the second must collide-resolve.
	first := r.NameOf("A.B")
	second := r.NameOf("A_B")
	if first == second {
		t.Errorf("collision not resolved: both %q", first)
	}
	if !strings.HasPrefix(second, first) {
		t.Errorf("collision name %q should extend %q", second, first)
	}
	if got := r.Registered(); len(got) != 3 || got[0] != "BRUNO.PKG.REC_TYP" {
		t.Errorf("Registered() = %v", got)
	}
}

func TestValidateShape(t *testing.T) {
	simpleRec := func() *objects.Type {
		return recordType("O", "P", "R",
			objects.Argument{Name: "N", Type: simpleType("NUMBER")},
			objects.Argument{Name: "T", Type: simpleType("VARCHAR2")})
	}
	ok := []struct {
		name string
		typ  *objects.Type
	}{
		{"simple", simpleType("NUMBER")},
		{"record_of_simple", simpleRec()},
		{"array_of_simple", collType("NUMS", simpleType("NUMBER"))},
		{"array_of_record", collType("TAB", simpleRec())},
	}
	for _, tc := range ok {
		t.Run("ok/"+tc.name, func(t *testing.T) {
			if err := tc.typ.ValidateShape(); err != nil {
				t.Errorf("ValidateShape() = %v, want nil", err)
			}
		})
	}

	bad := []struct {
		name string
		typ  *objects.Type
		want string
	}{
		{"array_of_array", collType("AA", collType("C", simpleType("NUMBER"))), "array of array"},
		{"array_in_record", recordType("O", "P", "R", objects.Argument{Name: "C", Type: collType("C", simpleType("NUMBER"))}), "array in record"},
		{"nested_record", recordType("O", "P", "R", objects.Argument{Name: "R2", Type: simpleRec()}), "nested record"},
		{"unknown", &objects.Type{}, "unsupported/unknown"},
		{"collection_without_elem", &objects.Type{Name: "C", TypeCode: "COLLECTION"}, "no element type"},
	}
	for _, tc := range bad {
		t.Run("bad/"+tc.name, func(t *testing.T) {
			err := tc.typ.ValidateShape()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ValidateShape() = %v, want error containing %q", err, tc.want)
			}
		})
	}
}

// TestObjectTypeName pins the single qualified name the object path hands to
// godror: OWNER.PACKAGE.TYPE for package-level PL/SQL types (USER_PLSQL_TYPES)
// and OWNER.TYPE for schema-level SQL types (USER_TYPES). Simple types have no
// object type name.
func TestObjectTypeName(t *testing.T) {
	schemaRec := &objects.Type{
		Owner: "MMB", Name: "BASIC_TYPEREC", TypeCode: "OBJECT",
		Arguments: []objects.Argument{
			{Name: "F_ID", Type: simpleType("NUMBER")},
			{Name: "F_VALUE", Type: simpleType("VARCHAR2")},
		},
	}
	schemaTab := &objects.Type{
		Owner: "BRUNO_OWNER", Name: "RO_MMB_BASIC_TYPETAB",
		TypeCode: "COLLECTION", Elem: schemaRec,
	}
	pkgRec := recordType("DEMO", "ORACALL_STUB", "SIMPLE_REC",
		objects.Argument{Name: "N", Type: simpleType("NUMBER")})
	pkgTab := &objects.Type{
		Owner: "DEMO", Package: "ORACALL_STUB", Name: "NUM_TAB",
		TypeCode: "COLLECTION", IndexBy: "BINARY_INTEGER",
		Elem: simpleType("NUMBER"),
	}
	for _, tc := range []struct {
		name string
		typ  *objects.Type
		want string
	}{
		{"simple", simpleType("NUMBER"), ""},
		{"nil", nil, ""},
		{"schema_object", schemaRec, "MMB.BASIC_TYPEREC"},
		{"schema_collection", schemaTab, "BRUNO_OWNER.RO_MMB_BASIC_TYPETAB"},
		{"package_record", pkgRec, "DEMO.ORACALL_STUB.SIMPLE_REC"},
		{"package_collection", pkgTab, "DEMO.ORACALL_STUB.NUM_TAB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.typ.ObjectTypeName(); got != tc.want {
				t.Errorf("ObjectTypeName() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestIndexSemantics pins the index-type discriminators: INDEX BY marks an
// associative array, and only integer-backed indexes (BINARY_INTEGER,
// PLS_INTEGER) are supported — INDEX BY VARCHAR2 is not.
func TestIndexSemantics(t *testing.T) {
	for _, tc := range []struct {
		name         string
		indexBy      string
		wantAssoc    bool
		wantIntIndex bool
	}{
		{"nested_table", "", false, true},
		{"binary_integer", "BINARY_INTEGER", true, true},
		{"pls_integer", "PLS_INTEGER", true, true},
		{"varchar2", "VARCHAR2", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			typ := collType("T", simpleType("NUMBER"))
			typ.IndexBy = tc.indexBy
			if got := typ.IsAssociative(); got != tc.wantAssoc {
				t.Errorf("IsAssociative() = %t, want %t", got, tc.wantAssoc)
			}
			if got := typ.HasIntegerIndex(); got != tc.wantIntIndex {
				t.Errorf("HasIntegerIndex() = %t, want %t", got, tc.wantIntIndex)
			}
		})
	}
	if (*objects.Type)(nil).IsAssociative() {
		t.Error("nil type should not be associative")
	}
	if !(*objects.Type)(nil).HasIntegerIndex() {
		t.Error("nil type should report a supported (absent) index")
	}
}

// TestValidateObjectShape pins the object-path shape rules: unlike the legacy
// ValidateShape, nesting (array of array, collection in record, nested record)
// is allowed; unresolved types and non-integer INDEX BY collections are
// rejected with clear errors.
func TestValidateObjectShape(t *testing.T) {
	simpleRec := func() *objects.Type {
		return recordType("O", "P", "R",
			objects.Argument{Name: "N", Type: simpleType("NUMBER")},
			objects.Argument{Name: "T", Type: simpleType("VARCHAR2")})
	}
	ok := []struct {
		name string
		typ  *objects.Type
	}{
		{"simple", simpleType("NUMBER")},
		{"record_of_simple", simpleRec()},
		{"array_of_simple", collType("NUMS", simpleType("NUMBER"))},
		{"array_of_record", collType("TAB", simpleRec())},
		{"array_of_array", collType("AA", collType("C", simpleType("NUMBER")))},
		{"array_in_record", recordType("O", "P", "R", objects.Argument{Name: "C", Type: collType("C", simpleType("NUMBER"))})},
		{"nested_record", recordType("O", "P", "R", objects.Argument{Name: "R2", Type: simpleRec()})},
		{"deep_nesting", collType("DEEP",
			recordType("O", "P", "R",
				objects.Argument{Name: "C", Type: collType("C", simpleRec())}))},
		{"varray", &objects.Type{Name: "V", TypeCode: "VARYING ARRAY", Elem: simpleType("NUMBER")}},
	}
	for _, tc := range ok {
		t.Run("ok/"+tc.name, func(t *testing.T) {
			if err := tc.typ.ValidateObjectShape(); err != nil {
				t.Errorf("ValidateObjectShape() = %v, want nil", err)
			}
		})
	}

	bad := []struct {
		name string
		typ  *objects.Type
		want string
	}{
		{"index_by_varchar2", &objects.Type{Name: "C", TypeCode: "COLLECTION", IndexBy: "VARCHAR2", Elem: simpleType("NUMBER")}, "INDEX BY VARCHAR2"},
		{"varchar2_nested_in_record", recordType("O", "P", "R", objects.Argument{Name: "K", Type: &objects.Type{Name: "C", TypeCode: "COLLECTION", IndexBy: "VARCHAR2", Elem: simpleType("NUMBER")}}), "R.K: associative array"},
		{"collection_without_elem", &objects.Type{Name: "C", TypeCode: "COLLECTION"}, "no element type"},
		{"unresolved_field", recordType("O", "P", "R", objects.Argument{Name: "X"}), "unresolved record field type"},
		{"unknown", &objects.Type{}, "unsupported/unknown"},
	}
	for _, tc := range bad {
		t.Run("bad/"+tc.name, func(t *testing.T) {
			err := tc.typ.ValidateObjectShape()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ValidateObjectShape() = %v, want error containing %q", err, tc.want)
			}
		})
	}
}

// TestObjectPathTypeMapping walks a small dictionary universe mixing both type
// worlds of PLAN.md 2.1 (schema-level USER_TYPES and package-level
// USER_PLSQL_TYPES) and pins the two names generation needs: the stable Go
// type name from the TypeRegistry, and the qualified ObjectTypeName godror
// resolves.
func TestObjectPathTypeMapping(t *testing.T) {
	numTab := &objects.Type{Owner: "DEMO", Package: "ORACALL_STUB", Name: "NUM_TAB",
		TypeCode: "COLLECTION", IndexBy: "BINARY_INTEGER", Elem: simpleType("NUMBER")}
	simpleRec := &objects.Type{Owner: "DEMO", Package: "ORACALL_STUB", Name: "SIMPLE_REC",
		TypeCode: "PL/SQL RECORD",
		Arguments: []objects.Argument{
			{Name: "ID", Type: simpleType("NUMBER")},
			{Name: "NAME", Type: simpleType("VARCHAR2")},
		}}
	recTab := &objects.Type{Owner: "DEMO", Package: "ORACALL_STUB", Name: "SIMPLE_REC_TAB",
		TypeCode: "COLLECTION", IndexBy: "BINARY_INTEGER", Elem: simpleRec}
	basicRec := &objects.Type{Owner: "MMB", Name: "BASIC_TYPEREC", TypeCode: "OBJECT",
		Arguments: []objects.Argument{
			{Name: "F_ID", Type: simpleType("NUMBER")},
			{Name: "F_VALUE", Type: simpleType("VARCHAR2")},
		}}
	basicTab := &objects.Type{Owner: "BRUNO_OWNER", Name: "RO_MMB_BASIC_TYPETAB",
		TypeCode: "COLLECTION", Elem: basicRec}

	types := []struct {
		typ         *objects.Type
		wantObjName string
		wantGoName  string
	}{
		{numTab, "DEMO.ORACALL_STUB.NUM_TAB", "DemoOracallStubNumTab"},
		{simpleRec, "DEMO.ORACALL_STUB.SIMPLE_REC", "DemoOracallStubSimpleRec"},
		{recTab, "DEMO.ORACALL_STUB.SIMPLE_REC_TAB", "DemoOracallStubSimpleRecTab"},
		{basicRec, "MMB.BASIC_TYPEREC", "MmbBasicTyperec"},
		{basicTab, "BRUNO_OWNER.RO_MMB_BASIC_TYPETAB", "BrunoOwnerRoMmbBasicTypetab"},
	}
	r := objects.NewTypeRegistry()
	for _, tc := range types {
		if err := tc.typ.ValidateObjectShape(); err != nil {
			t.Errorf("%s: ValidateObjectShape() = %v, want nil", tc.wantObjName, err)
		}
		if got := tc.typ.ObjectTypeName(); got != tc.wantObjName {
			t.Errorf("ObjectTypeName() = %q, want %q", got, tc.wantObjName)
		}
		goName := r.NameOf(tc.typ.QualifiedName())
		if goName != tc.wantGoName {
			t.Errorf("registry NameOf(%q) = %q, want %q", tc.wantObjName, goName, tc.wantGoName)
		}
		if again := r.NameOf(tc.typ.QualifiedName()); again != goName {
			t.Errorf("shared type not deduplicated: %q != %q", again, goName)
		}
	}
}
