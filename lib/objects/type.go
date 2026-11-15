// Copyright 2024, 2026 Tamás Gulácsi. All rights reserved.
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package objects

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"io"
	"strings"

	oracall "github.com/tgulacsi/oracall/lib"
)

type (
	Type struct {
		Elem *Type `json:"-"`
		// SELECT A.package_name, A.type_name, A.typecode, B.attr_type_owner, B.attr_type_name, B.attr_type_package, B.length, B.precision, B.scale, NULL AS index_by
		Owner, Package, Name        string
		TypeCode, CollType, IndexBy string
		Arguments                   []Argument
		TypeParams
	}
	Argument struct {
		Type *Type
		Name string
	}

	typeM struct {
		TypeIdx, ElemTypeIdx        uint
		Owner, Package, Name        string
		TypeCode, CollType, IndexBy string
		Arguments                   []argumentM
		Length, Precision, Scale    sql.NullInt32
	}
	argumentM struct {
		Name    string
		TypeIdx uint
	}
)

func (t *Type) IsZero() bool {
	return t == nil ||
		t.Name == "" ||
		t.TypeCode == "" ||
		t.Owner == "" && t.Package == "" && t.Name != "" && t.Length.Int32 == 0 && t.Precision.Int32 == 0 ||
		t.Elem == nil && t.IsColl() ||
		(t.Owner != "" || t.Package != "") && !t.IsColl() && len(t.Arguments) == 0
}

func (t Type) name(sep string) string {
	name := t.Name
	if t.Package != "" {
		name = t.Package + sep + name
	}
	if t.Owner != "" {
		name = t.Owner + sep + name
	}
	return name
}
func (t Type) IsColl() bool {
	switch t.TypeCode {
	case "COLLECTION", "TABLE", "VARYING ARRAY":
		return true
	default:
		return t.CollType != "" && t.CollType != "TABLE"
	}
}
func (t Type) String() string {
	if !t.composite() {
		return t.Name
	}
	var buf strings.Builder

	buf.WriteString(t.Owner)
	buf.WriteByte('.')
	if t.Package != "" {
		buf.WriteString(t.Package)
		buf.WriteByte('.')
	}
	buf.WriteString(t.Name)
	if t.Elem != nil {
		fmt.Fprintf(&buf, "[%s]", t.Elem)
	} else if len(t.Arguments) != 0 {
		fmt.Fprintf(&buf, "{%s}", t.Arguments)
	}
	return buf.String()
}
func (t Type) composite() bool {
	if t.Owner != "" || t.Package != "" {
		return true
	}
	return t.protoTypeName() == ""
}

func (t Type) ProtoMessageName() string {
	return oracall.CamelCase(strings.ReplaceAll(t.name("__"), "%", "__"))
}

func (t Type) WriteProtobufMessageType(ctx context.Context, w io.Writer) error {
	bw := bufio.NewWriter(w)
	// logger := zlog.SFromContext(ctx)
	fmt.Fprintf(bw, "\n// %s\nmessage %s {\n\toption (oracall_object_type) = %q;\n", t.name("."), t.ProtoMessageName(), t.OraType())
	if len(t.Arguments) != 0 {
		var i int
		for _, a := range t.Arguments {
			name := a.Name
			if strings.HasSuffix(name, "#") {
				name = name[:len(name)-1] + "_hidden"
			}
			s := a.Type
			oraType := s.OraType()
			var rule string
			// logger.Debug("attr", "t", t.Name, "a", a.Name, "type", fmt.Sprintf("%#v", s), "isColl", s.IsColl(), "elem", s.Elem)
			if s.IsColl() {
				rule = "repeated "
				if !isSimpleType(s.Name) && s.Elem != nil {
					s = s.Elem
				}
			} else if s.Elem != nil {
				rule = "repeated "
				s = s.Elem
				if name == "" {
					name = "record"
				}
			}
			if rule == "" && isNullablePLSIntegerType(s.Name) {
				rule = "optional "
			}
			i++
			fmt.Fprintf(bw, "\t%s%s %s = %d [(oracall_field_type) = %q];\n", rule, s.protoType(), strings.ToLower(name), i, oraType)
		}
	} else if s := t.Elem; s != nil {
		// A collection type gets a wrapper message whose single repeated
		// field carries the elements (see Type.collectionMessage).
		for _, f := range t.collectionMessage().Fields {
			f.Print(bw)
		}
	} else {
		fmt.Fprintf(bw, "\t  //c ?%#v\n", t)
		panic(fmt.Sprintf("%#v\n", t))
	}
	bw.WriteString("}\n")
	return bw.Flush()
}

func (t Type) OraType() string {
	if t.composite() {
		return t.name(".")
	}
	switch t.Name {
	case "CHAR", "VARCHAR2":
		return fmt.Sprintf("%s(%d)", t.Name, t.Length.Int32)
	case "NUMBER":
		if t.Precision.Valid {
			if t.Scale.Int32 != 0 {
				return fmt.Sprintf("NUMBER(%d,%d)", t.Precision.Int32, t.Scale.Int32)
			}
			return fmt.Sprintf("NUMBER(%d)", t.Precision.Int32)
		} else if t.Scale.Valid {
			return fmt.Sprintf("NUMBER(*,%d)", t.Scale.Int32)
		}
		return "NUMBER"
	default:
		return t.Name
	}
}

func (t Type) protoType() string {
	if t.Name == "XMLTYPE" && (t.Owner == "PUBLIC" || t.Owner == "SYS") ||
		t.Owner == "SYS" && strings.HasPrefix(t.Name, "JSON_") {
		return "string"
	}
	if t.composite() {
		return t.ProtoMessageName()
	}
	if typ := t.protoTypeName(); typ != "" {
		return typ
	}
	panic(fmt.Errorf("protoType(%q)", t.Name))
}

// typeBaseName strips a length/precision suffix ("VARCHAR2(100)",
// "NUMBER(12,2)") from an Oracle type name. The metadata layer keys scalar
// parameters by their full declaration (FromParams), while the name-based
// switches below must match the base name.
func typeBaseName(name string) string {
	if i := strings.IndexByte(name, '('); i >= 0 {
		return strings.TrimRight(name[:i], " ")
	}
	return name
}

func isSimpleType(s string) bool {
	switch typeBaseName(s) {
	case "XMLTYPE", "PUBLIC.XMLTYPE", "RAW", "LONG RAW", "BLOB",
		"VARCHAR2", "CHAR", "LONG", "CLOB", "PL/SQL ROWID",
		"BOOLEAN", "PL/SQL BOOLEAN",
		"DATE", "TIMESTAMP",
		"PL/SQL PLS INTEGER", "PL/SQL BINARY INTEGER",
		"BINARY_DOUBLE",
		"NUMBER", "INTEGER":
		return true
	default:
		return false
	}
}
func (t Type) protoTypeName() string {
	switch typeBaseName(t.Name) {
	case "RAW", "LONG RAW", "BLOB":
		return "bytes"
	case "VARCHAR2", "CHAR", "LONG", "CLOB", "PL/SQL ROWID", "XMLTYPE", "PUBLIC.XMLTYPE":
		return "string"
	case "BOOLEAN", "PL/SQL BOOLEAN":
		return "bool"
	case "DATE", "TIMESTAMP":
		return "google.protobuf.Timestamp"
	case "PL/SQL PLS INTEGER", "PL/SQL BINARY INTEGER":
		return "int32"
	case "BINARY_DOUBLE":
		return "double"
	case "NUMBER", "INTEGER":
		if t.Precision.Valid {
			if t.Scale.Int32 == 0 {
				if t.Precision.Int32 < 10 {
					return "int32"
				} else if t.Precision.Int32 < 19 {
					return "int64"
				}
			}
		}
		return "string"
	}
	return ""
}
func (t *Type) Valid() bool {
	return t != nil && t.Name != "" && (isSimpleType(t.Name) || t.Elem != nil || t.Arguments != nil)
}

// protoGoName converts a proto field name (snake_case, may have trailing underscores)
// to the Go identifier used by protoc-gen-go (e.g. "size_" → "Size_", "f_szorzo" → "FSzorzo").
func protoGoName(protoField string) string {
	trailing := len(protoField) - len(strings.TrimRight(protoField, "_"))
	inner := protoField[:len(protoField)-trailing]
	parts := strings.Split(inner, "_")
	var b strings.Builder
	for _, p := range parts {
		if p == "" {
			continue
		}
		b.WriteString(strings.ToUpper(p[:1]) + p[1:])
	}
	b.WriteString(strings.Repeat("_", trailing))
	return b.String()
}

// protoFieldName converts an Oracle attribute name to the proto field name.
func protoFieldName(oraName string) string {
	name := oraName
	if strings.HasSuffix(name, "#") {
		name = name[:len(name)-1] + "_hidden"
	}
	return strings.ToLower(name)
}

func (t Type) WriteOraToFrom(ctx context.Context, w io.Writer) error {
	bw := bufio.NewWriter(w)
	msgName := t.ProtoMessageName()

	// godror's ObjectWriter/ObjectScanner both require ObjectTypeName, which is
	// what lets a generated value be bound directly (IN) or as an sql.Out
	// destination (OUT) without hand-written object plumbing.
	if name := t.ObjectTypeName(); name != "" {
		fmt.Fprintf(bw, "\nfunc (x %s) ObjectTypeName() string { return %q }\n", msgName, name)
	}

	if t.IsColl() && t.Elem != nil {
		return t.writeCollectionOraToFrom(bw, msgName)
	}

	// WriteObject
	fmt.Fprintf(bw, "\nfunc (x %s) WriteObject(o *godror.Object) error {\n\tvar data godror.Data\n", msgName)
	for _, a := range t.Arguments {
		goName := protoGoName(protoFieldName(a.Name))
		s := a.Type
		if s.IsColl() {
			if s.Elem == nil {
				continue // unresolved collection, skip
			}
			fmt.Fprintf(bw, "\tif items := x.Get%s(); len(items) > 0 {\n", goName)
			fmt.Fprintf(bw, "\t\tattr, ok := o.ObjectType.Attributes[%q]\n", a.Name)
			fmt.Fprintf(bw, "\t\tif !ok { return fmt.Errorf(\"no attribute %s in %%s\", o.ObjectType.FullName()) }\n", a.Name)
			fmt.Fprintf(bw, "\t\tcoll, err := attr.ObjectType.NewCollection()\n")
			fmt.Fprintf(bw, "\t\tif err != nil { return fmt.Errorf(\"NewCollection %s: %%w\", err) }\n", a.Name)
			fmt.Fprintf(bw, "\t\tdefer coll.Object.Close()\n")
			fmt.Fprintf(bw, "\t\tfor _, item := range items {\n")
			if isSimpleType(s.Elem.Name) {
				fmt.Fprintf(bw, "\t\t\tvar d godror.Data\n")
				if isNullablePLSIntegerType(s.Elem.Name) {
					fmt.Fprintf(bw, "\t\t\tif item == nil { d.SetNull() } else if err := d.Set(*item); err != nil { return err }\n")
				} else if s.Elem.protoType() == "google.protobuf.Timestamp" {
					fmt.Fprintf(bw, "\t\t\tif item != nil { if err := d.Set(item.AsTime()); err != nil { return err } } else { d.SetNull() }\n")
				} else {
					fmt.Fprintf(bw, "\t\t\tif err := d.Set(%s); err != nil { return err }\n", s.Elem.writeObjectExpr("item"))
				}
				fmt.Fprintf(bw, "\t\t\tif err := coll.AppendData(&d); err != nil { return err }\n")
			} else {
				fmt.Fprintf(bw, "\t\t\tif attr.ObjectType.CollectionOf == nil { return fmt.Errorf(\"CollectionOf not set for %s\") }\n", a.Name)
				fmt.Fprintf(bw, "\t\t\telemObj, err := attr.ObjectType.CollectionOf.NewObject()\n")
				fmt.Fprintf(bw, "\t\t\tif err != nil { return err }\n")
				fmt.Fprintf(bw, "\t\t\tif err = item.WriteObject(elemObj); err != nil { return err }\n")
				fmt.Fprintf(bw, "\t\t\tif err = coll.AppendObject(elemObj); err != nil { return err }\n")
			}
			fmt.Fprintf(bw, "\t\t}\n")
			fmt.Fprintf(bw, "\t\tdata.SetObject(coll.Object)\n")
			fmt.Fprintf(bw, "\t\tif err = o.SetAttribute(%q, &data); err != nil { return fmt.Errorf(\"SetAttribute %s: %%w\", err) }\n", a.Name, a.Name)
			fmt.Fprintf(bw, "\t}\n")
		} else if isSimpleType(s.Name) {
			if isNullablePLSIntegerType(s.Name) {
				fmt.Fprintf(bw, "\tif x.%s == nil { data.SetNull() } else if err := data.Set(*x.%s); err != nil { return err }\n", goName, goName)
			} else if s.protoType() == "google.protobuf.Timestamp" {
				// A nil *timestamppb.Timestamp is Oracle NULL, not a panic.
				fmt.Fprintf(bw, "\tif v := x.Get%s(); v != nil { if err := data.Set(v.AsTime()); err != nil { return err } } else { data.SetNull() }\n", goName)
			} else {
				fmt.Fprintf(bw, "\tif err := data.Set(%s); err != nil { return err }\n", s.writeObjectExpr("x.Get"+goName+"()"))
			}
			fmt.Fprintf(bw, "\tif err := o.SetAttribute(%q, &data); err != nil { return err }\n", a.Name)
		} else {
			// nested object
			fmt.Fprintf(bw, "\tif sub := x.Get%s(); sub != nil {\n", goName)
			fmt.Fprintf(bw, "\t\tattr, ok := o.ObjectType.Attributes[%q]\n", a.Name)
			fmt.Fprintf(bw, "\t\tif !ok { return fmt.Errorf(\"no attribute %s in %%s\", o.ObjectType.FullName()) }\n", a.Name)
			fmt.Fprintf(bw, "\t\tsubObj, err := attr.ObjectType.NewObject()\n")
			fmt.Fprintf(bw, "\t\tif err != nil { return fmt.Errorf(\"NewObject %s: %%w\", err) }\n", a.Name)
			fmt.Fprintf(bw, "\t\tdefer subObj.Close()\n")
			fmt.Fprintf(bw, "\t\tif err = sub.WriteObject(subObj); err != nil { return fmt.Errorf(\"WriteObject %s: %%w\", err) }\n", a.Name)
			fmt.Fprintf(bw, "\t\tdata.SetObject(subObj)\n")
			fmt.Fprintf(bw, "\t\tif err = o.SetAttribute(%q, &data); err != nil { return fmt.Errorf(\"SetAttribute %s: %%w\", err) }\n", a.Name, a.Name)
			fmt.Fprintf(bw, "\t}\n")
		}
	}
	fmt.Fprintf(bw, "\treturn nil\n}\n")

	// Scan
	fmt.Fprintf(bw, "func (x *%s) Scan(v any) error {\n\tvar data godror.Data\n", msgName)
	fmt.Fprintf(bw, "\to, ok := v.(*godror.Object)\n\tif !ok { return fmt.Errorf(\"wanted Object, got %%T\", v) }\n")
	for _, a := range t.Arguments {
		goName := protoGoName(protoFieldName(a.Name))
		s := a.Type
		if s.IsColl() {
			if s.Elem == nil {
				continue
			}
			fmt.Fprintf(bw, "\tif err := o.GetAttribute(&data, %q); err != nil { return err }\n", a.Name)
			fmt.Fprintf(bw, "\tif collObj := data.GetObject(); collObj != nil {\n")
			fmt.Fprintf(bw, "\t\tcoll := collObj.Collection()\n")
			fmt.Fprintf(bw, "\t\tvar itemData godror.Data\n")
			fmt.Fprintf(bw, "\t\tfor i, err := coll.First(); err == nil; i, err = coll.Next(i) {\n")
			fmt.Fprintf(bw, "\t\t\tif err := coll.GetItem(&itemData, i); err != nil { return err }\n")
			if isSimpleType(s.Elem.Name) {
				if s.Elem.protoType() == "google.protobuf.Timestamp" {
					fmt.Fprintf(bw, "\t\t\tif itemData.IsNull() { x.%s = append(x.%s, nil) } else { x.%s = append(x.%s, timestamppb.New(itemData.GetTime())) }\n", goName, goName, goName, goName)
				} else {
					fmt.Fprintf(bw, "\t\t\tx.%s = append(x.%s, %s)\n", goName, goName, s.Elem.dataGetter("itemData"))
				}
			} else {
				fmt.Fprintf(bw, "\t\t\tif subObj := itemData.GetObject(); subObj != nil {\n")
				fmt.Fprintf(bw, "\t\t\t\telem := new(%s)\n", s.Elem.ProtoMessageName())
				fmt.Fprintf(bw, "\t\t\t\tif err := elem.Scan(subObj); err != nil { return err }\n")
				fmt.Fprintf(bw, "\t\t\t\tx.%s = append(x.%s, elem)\n", goName, goName)
				fmt.Fprintf(bw, "\t\t\t}\n")
			}
			fmt.Fprintf(bw, "\t\t}\n\t}\n")
		} else if isSimpleType(s.Name) {
			fmt.Fprintf(bw, "\tif err := o.GetAttribute(&data, %q); err != nil { return err }\n", a.Name)
			if isNullablePLSIntegerType(s.Name) {
				fmt.Fprintf(bw, "\tif data.IsNull() { x.%s = nil } else { v := int32(data.GetInt64()); x.%s = &v }\n", goName, goName)
			} else if s.protoType() == "google.protobuf.Timestamp" {
				// Oracle NULL scans as nil, not as the zero time.
				fmt.Fprintf(bw, "\tif data.IsNull() { x.%s = nil } else { x.%s = timestamppb.New(data.GetTime()) }\n", goName, goName)
			} else {
				fmt.Fprintf(bw, "\tx.%s = %s\n", goName, s.dataGetter("data"))
			}
		} else {
			// nested object
			fmt.Fprintf(bw, "\tif err := o.GetAttribute(&data, %q); err != nil { return err }\n", a.Name)
			fmt.Fprintf(bw, "\tif subObj := data.GetObject(); subObj != nil {\n")
			fmt.Fprintf(bw, "\t\tx.%s = new(%s)\n", goName, s.ProtoMessageName())
			fmt.Fprintf(bw, "\t\tif err := x.%s.Scan(subObj); err != nil { return err }\n", goName)
			fmt.Fprintf(bw, "\t}\n")
		}
	}
	fmt.Fprintf(bw, "\treturn nil\n}\n")

	if !t.IsColl() && t.composite() {
		writeOraBinds(bw, msgName, t)
	}
	return bw.Flush()
}

// hasRecordAttr reports whether the record has a record-valued attribute. Such
// an attribute cannot be set through ODPI-C (ORA-21602, see GODROR.md), so a
// record that has one cannot be bound as a single object and must be assembled
// field by field instead.
func (t Type) hasRecordAttr() bool {
	for _, a := range t.Arguments {
		if s := a.Type; !s.IsColl() && !isSimpleType(s.Name) && len(s.Arguments) != 0 {
			return true
		}
	}
	return false
}

// writeOraBinds emits OraBinds, which describes how to build the record inside
// a PL/SQL DECLARE block from individual bind values. This is the direct
// alternative to setting record-valued attributes: no context/Execer round trip
// is needed, because the assignments become part of the caller's own statement.
//
// A record-valued attribute whose own type has no record attributes is bound as
// a single object (its WriteObject works); one that nests further is expanded
// recursively. Collections are bound as their wrapper objects.
func writeOraBinds(bw *bufio.Writer, msgName string, t Type) {
	fmt.Fprintf(bw, "\n// OraBinds appends the bind values and PL/SQL assignments that build this\n")
	fmt.Fprintf(bw, "// record under prefix in a DECLARE block. Nested records are assigned field\n")
	fmt.Fprintf(bw, "// by field because ODPI-C cannot set a record-valued attribute (ORA-21602,\n")
	fmt.Fprintf(bw, "// GODROR.md); leaf records and collections are bound as objects.\n")
	fmt.Fprintf(bw, "func (x *%s) OraBinds(prefix string, args []any) (stmts []string, binds []any) {\n", msgName)
	fmt.Fprintf(bw, "\tadd := func(path string, v any) {\n")
	fmt.Fprintf(bw, "\t\tbinds = append(binds, v)\n")
	fmt.Fprintf(bw, "\t\tstmts = append(stmts, fmt.Sprintf(\"%%s.%%s := :%%d\", prefix, path, len(args)+len(binds)))\n")
	fmt.Fprintf(bw, "\t}\n\t_ = add\n")
	for _, a := range t.Arguments {
		goName := protoGoName(protoFieldName(a.Name))
		s := a.Type
		switch {
		case isSimpleType(s.Name):
			if isNullablePLSIntegerType(s.Name) {
				fmt.Fprintf(bw, "\tif v := x.Get%s(); v != nil { add(%q, *v) }\n", goName, a.Name)
			} else if s.protoType() == "google.protobuf.Timestamp" {
				fmt.Fprintf(bw, "\tif v := x.Get%s(); v != nil { add(%q, v.AsTime()) }\n", goName, a.Name)
			} else {
				fmt.Fprintf(bw, "\tadd(%q, %s)\n", a.Name, s.writeObjectExpr("x.Get"+goName+"()"))
			}
		case s.IsColl():
			if s.Elem == nil || s.Elem.IsColl() {
				// Unresolved collection, or collection of collection: the
				// generated field has no one-dimensional bindable form.
				fmt.Fprintf(bw, "\t// %s: nested/unresolved collection, skipped\n", a.Name)
				continue
			}
			fmt.Fprintf(bw, "\tif items := x.Get%s(); len(items) > 0 {\n", goName)
			fmt.Fprintf(bw, "\t\tadd(%q, &%s{Elem: items})\n", a.Name, s.ProtoMessageName())
			fmt.Fprintf(bw, "\t}\n")
		default:
			// record-valued attribute
			if s.hasRecordAttr() {
				fmt.Fprintf(bw, "\tif sub := x.Get%s(); sub != nil {\n", goName)
				fmt.Fprintf(bw, "\t\tmerged := make([]any, 0, len(args)+len(binds))\n")
				fmt.Fprintf(bw, "\t\tmerged = append(merged, args...)\n")
				fmt.Fprintf(bw, "\t\tmerged = append(merged, binds...)\n")
				fmt.Fprintf(bw, "\t\tsubStmts, subBinds := sub.OraBinds(prefix+%q, merged)\n", "."+a.Name)
				fmt.Fprintf(bw, "\t\tstmts = append(stmts, subStmts...)\n")
				fmt.Fprintf(bw, "\t\tbinds = append(binds, subBinds...)\n")
				fmt.Fprintf(bw, "\t}\n")
			} else {
				fmt.Fprintf(bw, "\tif sub := x.Get%s(); sub != nil { add(%q, sub) }\n", goName, a.Name)
			}
		}
	}
	fmt.Fprintf(bw, "\treturn stmts, binds\n}\n")
}

// writeCollectionOraToFrom emits the WriteObject/Scan pair of a collection
// wrapper message. The wrapper holds the elements in a single repeated field
// (Elem): scalars are appended/read as godror.Data, record/collection elements
// as element objects of the collection's ObjectType.CollectionOf (verified
// live for both PL/SQL records and nested collections).
func (t Type) writeCollectionOraToFrom(bw *bufio.Writer, msgName string) error {
	elem := t.Elem
	const goName = "Elem"

	fmt.Fprintf(bw, "\nfunc (x %s) WriteObject(o *godror.Object) error {\n", msgName)
	if isSimpleType(elem.Name) {
		fmt.Fprintf(bw, "\tvar data godror.Data\n")
	}
	fmt.Fprintf(bw, "\tcoll := o.Collection()\n")
	fmt.Fprintf(bw, "\tfor _, item := range x.Get%s() {\n", goName)
	if isSimpleType(elem.Name) {
		if isNullablePLSIntegerType(elem.Name) {
			fmt.Fprintf(bw, "\t\tif item == nil { data.SetNull() } else if err := data.Set(*item); err != nil { return err }\n")
		} else if elem.protoType() == "google.protobuf.Timestamp" {
			fmt.Fprintf(bw, "\t\tif item != nil { if err := data.Set(item.AsTime()); err != nil { return err } } else { data.SetNull() }\n")
		} else {
			fmt.Fprintf(bw, "\t\tif err := data.Set(%s); err != nil { return err }\n", elem.writeObjectExpr("item"))
		}
		fmt.Fprintf(bw, "\t\tif err := coll.AppendData(&data); err != nil { return err }\n")
	} else {
		fmt.Fprintf(bw, "\t\tif o.ObjectType.CollectionOf == nil { return fmt.Errorf(\"CollectionOf not set for %%s\", o.ObjectType.FullName()) }\n")
		fmt.Fprintf(bw, "\t\telemObj, err := o.ObjectType.CollectionOf.NewObject()\n")
		fmt.Fprintf(bw, "\t\tif err != nil { return fmt.Errorf(\"NewObject %%s: %%w\", o.ObjectType.FullName(), err) }\n")
		fmt.Fprintf(bw, "\t\tif err = item.WriteObject(elemObj); err != nil { return err }\n")
		fmt.Fprintf(bw, "\t\tif err = coll.AppendObject(elemObj); err != nil { return err }\n")
	}
	fmt.Fprintf(bw, "\t}\n\treturn nil\n}\n")

	fmt.Fprintf(bw, "func (x *%s) Scan(v any) error {\n\to, ok := v.(*godror.Object)\n\tif !ok { return fmt.Errorf(\"wanted Object, got %%T\", v) }\n\tvar data godror.Data\n", msgName)
	fmt.Fprintf(bw, "\tcoll := o.Collection()\n")
	fmt.Fprintf(bw, "\tfor i, err := coll.First(); err == nil; i, err = coll.Next(i) {\n")
	fmt.Fprintf(bw, "\t\tif err := coll.GetItem(&data, i); err != nil { return err }\n")
	if isSimpleType(elem.Name) {
		if isNullablePLSIntegerType(elem.Name) {
			fmt.Fprintf(bw, "\t\tif data.IsNull() { x.%s = append(x.%s, nil) } else { v := int32(data.GetInt64()); x.%s = append(x.%s, &v) }\n", goName, goName, goName, goName)
		} else if elem.protoType() == "google.protobuf.Timestamp" {
			fmt.Fprintf(bw, "\t\tif data.IsNull() { x.%s = append(x.%s, nil) } else { x.%s = append(x.%s, timestamppb.New(data.GetTime())) }\n", goName, goName, goName, goName)
		} else {
			fmt.Fprintf(bw, "\t\tx.%s = append(x.%s, %s)\n", goName, goName, elem.dataGetter("data"))
		}
	} else {
		fmt.Fprintf(bw, "\t\tif subObj := data.GetObject(); subObj != nil {\n")
		fmt.Fprintf(bw, "\t\t\telem := new(%s)\n", elem.ProtoMessageName())
		fmt.Fprintf(bw, "\t\t\tif err := elem.Scan(subObj); err != nil { return err }\n")
		fmt.Fprintf(bw, "\t\t\tx.%s = append(x.%s, elem)\n", goName, goName)
		fmt.Fprintf(bw, "\t\t}\n")
	}
	fmt.Fprintf(bw, "\t}\n\treturn nil\n}\n")
	return bw.Flush()
}

func writeArguments(bw *bufio.Writer, args []Argument) error {
	var i int
	for _, a := range args {
		name := a.Name
		if strings.HasSuffix(name, "#") {
			name = name[:len(name)-1] + "_hidden"
		}
		s := a.Type
		oraType := s.OraType()
		var rule string
		if s.IsColl() {
			rule = "repeated "
			if !isSimpleType(s.Name) && s.Elem != nil {
				s = s.Elem
			}
		} else if s.Elem != nil {
			rule = "repeated "
			s = s.Elem
			if name == "" {
				name = "record"
			}
		}
		if rule == "" && isNullablePLSIntegerType(s.Name) {
			rule = "optional "
		}
		i++
		fmt.Fprintf(bw, "\t%s%s %s = %d [(oracall_field_type) = %q];\n",
			rule, s.protoType(), strings.ToLower(name), i, oraType)
	}
	return nil
}

// writeObjectExpr returns a Go expression that converts val to something data.Set() accepts.
func (t Type) writeObjectExpr(val string) string {
	switch t.protoType() {
	case "google.protobuf.Timestamp":
		return val + ".AsTime()"
	default:
		return val
	}
}

func (t Type) dataGetter(dataName string) string {
	switch t.protoType() {
	case "bool":
		return dataName + ".GetBool()"
	case "google.protobuf.Timestamp":
		return "timestamppb.New(" + dataName + ".GetTime())"
	case "string":
		return "string(" + dataName + ".GetBytes())"
	case "bytes":
		return dataName + ".GetBytes()"
	case "int32", "sint32":
		return "int32(" + dataName + ".GetInt64())"
	case "int64":
		return dataName + ".GetInt64()"
	case "double":
		return dataName + ".GetFloat64()"
	default:
		if strings.ContainsRune(t.protoType(), '_') {
			return dataName + ".GetObject() // " + t.protoType()
		}
	}
	panic(fmt.Errorf("no dataGetter for %s (%#v)", t.protoType(), t))
}
