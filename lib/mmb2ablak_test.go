// Copyright 2026 Tamás Gulácsi
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oracall

import (
	"bytes"
	"fmt"
	"testing"
)

// tryGenSurface attempts to generate both the PL/SQL binding block and the
// protobuf schema for one function, recovering from panics (the PL/SQL path
// panics on unsupported argument shapes instead of returning an error). It
// reports whether generation succeeded and, if not, why.
func tryGenSurface(fn Function, seen map[string]struct{}) (ok bool, reason string) {
	defer func() {
		if r := recover(); r != nil {
			ok = false
			reason = fmt.Sprintf("%v", r)
		}
	}()

	plsql, _ := fn.PlsqlBlock("")
	if plsql == "" {
		return false, "empty PL/SQL block"
	}

	var buf bytes.Buffer
	if err := fn.SaveProtobuf(&buf, seen); err != nil {
		return false, "protobuf: " + err.Error()
	}
	return true, ""
}

// TestMMB2ABLAKSurface is the Oracle-free test surface for the real
// DB_MMB2ABLAK package, driven by its USER_ARGUMENTS metadata
// (../testdata/db_mmb2ablak.csv). It feeds every procedure through PL/SQL and
// protobuf generation, asserting that all of them generate cleanly.
//
// This pins the generator's supported surface against a real, large package
// without a database. The two procedures that used to be gaps
// (kontakt_kut_akr_uf_tolt and wa_torolt_tetelek) take schema-level Oracle
// OBJECT/collection arguments (MMB.BASIC_TYPEREC, MMB.BASIC_TYPETAB); parsing
// OBJECT as a record and the nested collection element as a table closes the
// "unknown simple type" gap, so they now generate like their PL/SQL-typed
// twins. Binding nested collections is still the legacy shim path (see the
// array-of-array limitation in PLAN.md/README.md).
func TestMMB2ABLAKSurface(t *testing.T) {
	const wantTotal, wantSupported = 85, 85

	fns, err := ParseCsvFile("../testdata/db_mmb2ablak.csv", nil)
	if err != nil {
		t.Fatalf("ParseCsvFile: %v", err)
	}
	if len(fns) != wantTotal {
		t.Fatalf("got %d functions, want %d", len(fns), wantTotal)
	}

	supported := 0
	seen := make(map[string]struct{}, 16)
	for _, fn := range fns {
		ok, reason := tryGenSurface(fn, seen)
		if !ok {
			t.Errorf("gap %s: %s", fn.Name(), reason)
			continue
		}
		supported++
	}
	if supported != wantSupported {
		t.Errorf("got %d supported procedures, want %d", supported, wantSupported)
	}
}
