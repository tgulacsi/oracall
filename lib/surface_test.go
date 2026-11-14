// Copyright 2026 Tamás Gulácsi
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oracall

import (
	"bytes"
	"strings"
	"testing"
)

// surfaceCSVHeader is the column order exported by lib/readcsv.go (and by
// `oracall call -dump`); every row below uses exactly these 18 columns.
const surfaceCSVHeader = "OBJECT_ID;SUBPROGRAM_ID;PACKAGE_NAME;OBJECT_NAME;DATA_LEVEL;POSITION;ARGUMENT_NAME;IN_OUT;DATA_TYPE;DATA_PRECISION;DATA_SCALE;CHARACTER_SET_NAME;PLS_TYPE;CHAR_LENGTH;TYPE_LINK;TYPE_OWNER;TYPE_NAME;TYPE_SUBNAME\n"

// TestSupportedShapes is the canonical, Oracle-free test surface for every
// argument shape the generator supports today. It feeds USER_ARGUMENTS-shaped
// CSV through parsing, PL/SQL block generation, and protobuf generation, so the
// supported surface is exercised consistently and without a database.
//
// Supported: simple scalars, arrays of simple types, records of simple types,
// and arrays of records of simple types. Deliberately not exercised (they are
// unsupported): array of array, array inside a record, nested records.
func TestSupportedShapes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		csv       string
		wantPlsql []string
	}{
		{
			name: "simple_scalars",
			csv: surfaceCSVHeader +
				"1;1;STUB;PROC;0;1;TXT;IN OUT;VARCHAR2;;;CHAR_CS;VARCHAR2;100;;;;\n" +
				"1;1;STUB;PROC;0;2;NUM;IN OUT;NUMBER;12;2;;NUMBER;0;;;;\n" +
				"1;1;STUB;PROC;0;3;DT;OUT;DATE;;;;DATE;0;;;;\n",
			wantPlsql: []string{"DECLARE", "BEGIN"},
		},
		{
			name: "array_of_simple",
			csv: surfaceCSVHeader +
				"1;1;STUB;PROC;0;1;NUMS;IN;PL/SQL TABLE;;;;;0;;;;\n" +
				"1;1;STUB;PROC;1;1;;IN;NUMBER;;;;NUMBER;0;;;;\n",
			wantPlsql: []string{"IS TABLE OF", "INDEX BY BINARY_INTEGER"},
		},
		{
			name: "record_of_simple",
			csv: surfaceCSVHeader +
				"1;1;STUB;PROC;0;1;REC;IN;PL/SQL RECORD;;;;;0;;;;\n" +
				"1;1;STUB;PROC;1;1;NUM;IN;NUMBER;12;2;;NUMBER;0;;;;\n" +
				"1;1;STUB;PROC;1;2;TXT;IN;VARCHAR2;;;CHAR_CS;VARCHAR2;100;;;;\n",
			wantPlsql: []string{"IS RECORD"},
		},
		{
			name: "array_of_record",
			csv: surfaceCSVHeader +
				"1;1;STUB;PROC;0;1;TAB;IN;PL/SQL TABLE;;;;;0;;;;\n" +
				"1;1;STUB;PROC;1;1;;IN;PL/SQL RECORD;;;;;0;;;;\n" +
				"1;1;STUB;PROC;2;1;NUM;IN;NUMBER;12;2;;NUMBER;0;;;;\n" +
				"1;1;STUB;PROC;2;2;TXT;IN;VARCHAR2;;;CHAR_CS;VARCHAR2;100;;;;\n",
			wantPlsql: []string{"IS TABLE OF"},
		},
		{
			// A schema-level SQL OBJECT used directly: OBJECT is modeled as a
			// record, and its qualified type name is used for the declaration.
			name: "object_record",
			csv: surfaceCSVHeader +
				"1;1;STUB;PROC;0;1;REC;IN;OBJECT;;;;OBJECT;0;;MMB;;BASIC_TYPEREC\n" +
				"1;1;STUB;PROC;1;1;F_ID;IN;NUMBER;12;2;;NUMBER;0;;;;\n" +
				"1;1;STUB;PROC;1;2;F_VALUE;IN;VARCHAR2;;;CHAR_CS;VARCHAR2;2000;;;;\n",
			wantPlsql: []string{"MMB.BASIC_TYPEREC", ".f_id :="},
		},
		{
			// A schema-level collection of a schema-level OBJECT: a table of
			// records, declared with the (dot-normalized) collection type.
			name: "array_of_object_record",
			csv: surfaceCSVHeader +
				"1;1;STUB;PROC;0;1;TAB;IN;TABLE;;;;;0;;BRUNO_OWNER;RO_MMB_BASIC_TYPETAB;\n" +
				"1;1;STUB;PROC;1;1;;IN;OBJECT;;;;OBJECT;0;;MMB;;BASIC_TYPEREC\n" +
				"1;1;STUB;PROC;2;1;F_ID;IN;NUMBER;12;2;;NUMBER;0;;;;\n" +
				"1;1;STUB;PROC;2;2;F_VALUE;IN;VARCHAR2;;;CHAR_CS;VARCHAR2;2000;;;;\n",
			wantPlsql: []string{"BRUNO_OWNER.RO_MMB_BASIC_TYPETAB", "extend;"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fns, err := ParseCsv(strings.NewReader(tc.csv), nil)
			if err != nil {
				t.Fatalf("ParseCsv: %v", err)
			}
			if len(fns) != 1 {
				t.Fatalf("got %d functions, want 1", len(fns))
			}
			plsql, _ := fns[0].PlsqlBlock("")
			t.Logf("PL/SQL block:\n%s", plsql)
			for _, want := range tc.wantPlsql {
				if !strings.Contains(plsql, want) {
					t.Errorf("PL/SQL block missing %q", want)
				}
			}

			var proto bytes.Buffer
			if err := SaveProtobuf(t.Context(), &proto, fns, "pb", "stub/pb"); err != nil {
				t.Fatalf("SaveProtobuf: %v", err)
			}
			if !strings.Contains(proto.String(), "message ") {
				t.Errorf("protobuf output has no message:\n%s", proto.String())
			}
		})
	}
}

// TestNestedCollectionMetadata pins how USER_ARGUMENTS metadata for
// schema-level OBJECT and nested-collection arguments is parsed. Oracle reports
// a collection of a schema-level collection (e.g. PL/SQL TABLE of
// MMB.BASIC_TYPETAB) as an outer PL/SQL TABLE whose element is another TABLE,
// with the OBJECT record underneath. The parser must build
// TABLE -> TABLE -> RECORD and normalize the qualified names, dropping the
// empty TYPE_SUBNAME/TYPE_LINK artifacts ("MMB..BASIC_TYPEREC@" ->
// "MMB.BASIC_TYPEREC").
func TestNestedCollectionMetadata(t *testing.T) {
	const csvData = surfaceCSVHeader +
		"1;1;STUB;PROC;0;1;TAB;OUT;PL/SQL TABLE;;;;;0;;OWNER;OUTER_TAB;\n" +
		"1;1;STUB;PROC;1;2;;OUT;TABLE;;;;;0;;MMB;;BASIC_TYPETAB\n" +
		"1;1;STUB;PROC;2;3;;OUT;OBJECT;;;;OBJECT;0;;MMB;;BASIC_TYPEREC\n" +
		"1;1;STUB;PROC;3;4;F_ID;OUT;NUMBER;12;2;;NUMBER;0;;;;\n" +
		"1;1;STUB;PROC;3;5;F_VALUE;OUT;VARCHAR2;;;CHAR_CS;VARCHAR2;2000;;;;\n"

	fns, err := ParseCsv(strings.NewReader(csvData), nil)
	if err != nil {
		t.Fatalf("ParseCsv: %v", err)
	}
	if len(fns) != 1 || len(fns[0].Args) != 1 {
		t.Fatalf("got %d functions (%d args), want 1 (1 arg)", len(fns), len(fns[0].Args))
	}

	outer := fns[0].Args[0]
	if outer.Flavor != FLAVOR_TABLE {
		t.Fatalf("outer flavor = %s, want TABLE", outer.Flavor)
	}
	if got, want := outer.TypeName, "OWNER.OUTER_TAB"; got != want {
		t.Errorf("outer TypeName = %q, want %q", got, want)
	}
	inner := outer.TableOf
	if inner == nil || inner.Flavor != FLAVOR_TABLE {
		t.Fatalf("element = %v (%s), want a TABLE", inner, flavorOf(inner))
	}
	if got, want := inner.TypeName, "MMB.BASIC_TYPETAB"; got != want {
		t.Errorf("element TypeName = %q, want %q", got, want)
	}
	rec := inner.TableOf
	if rec == nil || rec.Flavor != FLAVOR_RECORD {
		t.Fatalf("inner element = %v (%s), want a RECORD", rec, flavorOf(rec))
	}
	if got, want := rec.TypeName, "MMB.BASIC_TYPEREC"; got != want {
		t.Errorf("record TypeName = %q, want %q", got, want)
	}
	if got, want := len(rec.RecordOf), 2; got != want {
		t.Fatalf("record has %d fields, want %d", got, want)
	}
	for i, want := range []struct{ name, absType string }{
		{"f_id", "NUMBER(12, 2)"},
		{"f_value", "VARCHAR2(2000)"},
	} {
		if got := rec.RecordOf[i].Name; got != want.name {
			t.Errorf("field %d name = %q, want %q", i, got, want.name)
		}
		if got := rec.RecordOf[i].AbsType; got != want.absType {
			t.Errorf("field %d AbsType = %q, want %q", i, got, want.absType)
		}
	}
}

func flavorOf(arg *Argument) string {
	if arg == nil {
		return "nil"
	}
	return arg.Flavor.String()
}
