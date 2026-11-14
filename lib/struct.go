// Copyright 2013, 2026 Tamás Gulácsi
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oracall

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	MarkNull = "\u2400" // 0x2400 = nul
	//MarkValid  = "\u6eff" // 0x6eff = fill; full, satisfied
	MarkValid = "Valid" // 0x6eff = fill; full, satisfied
	//MarkHidden = "\u533f"     // 0x533f = hide
	MarkHidden = "_hidden"

	DefaultMaxVARCHARLength = 32767
	DefaultMaxRAWLength     = 32767
	DefaultMaxCHARLength    = 10
)

type Function struct {
	LastDDL           time.Time `json:",omitzero"`
	Replacement       *Function `json:",omitempty"`
	Returns           *Argument `json:",omitempty"`
	Package           string    `json:",omitzero"`
	name, alias       string
	Documentation     string     `json:",omitzero"`
	Args              []Argument `json:",omitempty"`
	Tag               []string   `json:",omitempty"`
	handle            []string
	maxTableSize      int
	ReplacementIsJSON bool `json:",omitzero"`
}

func (f Function) MarshalJSONTo(enc *jsontext.Encoder) error {
	W := func(k string, v any) { enc.WriteToken(jsontext.String(k)); json.MarshalEncode(enc, v) }
	enc.WriteToken(jsontext.BeginObject)
	W("Package", f.Package)
	W("Name", f.name)
	if f.alias != "" {
		W("Alias", f.alias)
	}
	W("RealName", f.RealName())
	W("LastDDL", f.LastDDL)
	if f.Replacement != nil {
		W("Replacement", f.Replacement)
		if f.ReplacementIsJSON {
			W("ReplacementIsJSON", true)
		}
	}
	if f.Returns != nil {
		W("Returns", f.Returns)
	}
	if f.Documentation != "" {
		W("Documentation", f.Documentation)
	}
	W("Args", f.Args)
	if len(f.Tag) != 0 {
		W("Tag", f.Tag)
	}
	if len(f.handle) != 0 {
		W("Handle", f.handle)
	}
	if f.maxTableSize != 0 {
		W("MaxTableSize", f.maxTableSize)
	}
	return enc.WriteToken(jsontext.EndObject)
}

func (f Function) Name() string {
	nm := strings.ToLower(f.name)
	if f.alias != "" {
		nm = strings.ToLower(f.name)
	}
	if f.Package == "" {
		return nm
	}
	return UnoCap(f.Package) + "." + nm
}
func (f Function) RealName() string {
	if f.Replacement != nil {
		return f.Replacement.RealName()
	}
	nm := strings.ToLower(f.name)
	if f.Package == "" {
		return nm
	}
	return UnoCap(f.Package) + "." + nm
}

func (f Function) String() string {
	args := make([]string, len(f.Args))
	for i := range args {
		args[i] = f.Args[i].String()
	}
	s := f.Name() + "(" + strings.Join(args, ", ") + ")"
	if f.Documentation == "" {
		return s
	}
	return s + "\n" + f.Documentation
}

func (f Function) HasCursorOut() bool {
	if f.Returns != nil &&
		f.Returns.IsOutput() && f.Returns.Type == "REF CURSOR" {
		return true
	}
	for _, arg := range f.Args {
		if arg.IsOutput() && arg.Type == "REF CURSOR" {
			return true
		}
	}
	return false
}

type direction uint8

func (dir direction) IsInput() bool  { return dir&DIR_IN > 0 }
func (dir direction) IsOutput() bool { return dir&DIR_OUT > 0 }
func (dir direction) String() string {
	switch dir {
	case DIR_IN:
		return "IN"
	case DIR_OUT:
		return "OUT"
	case DIR_INOUT:
		return "INOUT"
	}
	return fmt.Sprintf("%d", dir)
}
func (dir direction) MarshalText() ([]byte, error) {
	return []byte(dir.String()), nil
}

const (
	DIR_IN    = direction(1)
	DIR_OUT   = direction(2)
	DIR_INOUT = direction(3)
)

type flavor uint8

func (f flavor) String() string {
	switch f {
	case FLAVOR_SIMPLE:
		return "SIMPLE"
	case FLAVOR_RECORD:
		return "RECORD"
	case FLAVOR_TABLE:
		return "TABLE"
	}
	return fmt.Sprintf("%d", f)
}
func (f flavor) MarshalText() ([]byte, error) {
	return []byte(f.String()), nil
}

const (
	FLAVOR_SIMPLE = flavor(0)
	FLAVOR_RECORD = flavor(1)
	FLAVOR_TABLE  = flavor(2)
)

type Argument struct {
	TableOf       *Argument `json:",omitempty"` // this argument is a table (array) of this type
	mu            *sync.Mutex
	goTypeName    string
	Name          string          `json:",omitzero"`
	Type          string          `json:",omitzero"`
	TypeName      string          `json:",omitzero"`
	AbsType       string          `json:",omitzero"`
	Charset       string          `json:",omitzero"`
	IndexBy       string          `json:",omitzero"`
	Documentation string          `json:",omitzero"`
	RecordOf      []NamedArgument `json:",omitzero"` //this argument is a record (map) of this type
	PlsType
	Charlength uint      `json:",omitzero"`
	Flavor     flavor    `json:",omitzero"`
	Direction  direction `json:",omitzero"`
	Precision  uint8     `json:",omitzero"`
	Scale      uint8     `json:",omitzero"`
}

type NamedArgument struct {
	*Argument
	Name string
}

func (a Argument) OracleName() string {
	switch a.Flavor {
	case FLAVOR_RECORD:
		return a.PlsType.String()
	case FLAVOR_TABLE:
		return a.PlsType.String()
	}
	typ := a.Type
	switch typ {
	case "CHAR", "NCHAR", "VARCHAR2", "NVARCHAR2":
		return typ + fmt.Sprintf("(%d)", a.Charlength)
	case "NUMBER":
		if a.Precision <= 0 {
			if a.Scale > 0 {
				return typ + fmt.Sprintf("(*,%d)", a.Scale)
			}
		} else {
			if a.Scale <= 0 {
				return typ + fmt.Sprintf("(%d)", a.Precision)
			} else {
				return typ + fmt.Sprintf("(%d,%d)", a.Precision, a.Scale)
			}
		}
	}
	return typ
}

func (a Argument) TypeString(prefix, indent string) string {
	typ := a.Type
	var suffix string
	var buf strings.Builder
	switch a.Flavor {
	case FLAVOR_RECORD:
		fmt.Fprintf(&buf, "%s%s{\n", prefix, a.PlsType)
		for _, b := range a.RecordOf {
			fmt.Fprintf(&buf, "%s%s- %s - %s\n", prefix, indent, b.Name, b.TypeString(prefix+indent, indent))
		}
		buf.WriteString(prefix + "}")
		return buf.String()
	case FLAVOR_TABLE:
		fmt.Fprintf(&buf, "%s%s[%s]\n", prefix, a.PlsType, a.TableOf.TypeString(prefix+indent, indent))
		return buf.String()
	}
	switch typ {
	case "CHAR", "NCHAR", "VARCHAR2", "NVARCHAR2":
		suffix = fmt.Sprintf("(%d)", a.Charlength)
	case "NUMBER":
		if a.Precision <= 0 {
			if a.Scale <= 0 {
				suffix = ""
			} else {
				suffix = fmt.Sprintf("(*,%d)", a.Scale)
			}
		} else {
			if a.Scale <= 0 {
				suffix = fmt.Sprintf("(%d)", a.Precision)
			} else {
				suffix = fmt.Sprintf("(%d,%d)", a.Precision, a.Scale)
			}
		}
	}
	return typ + suffix
}

func (a Argument) String() string {
	typ := a.Type
	switch a.Flavor {
	case FLAVOR_RECORD:
		typ = fmt.Sprintf("%s{%v}", a.PlsType, a.RecordOf)
	case FLAVOR_TABLE:
		typ = fmt.Sprintf("%s[%v]", a.PlsType, a.TableOf)
	}
	return a.Name + " " + a.Direction.String() + " " + typ
}

func (a Argument) IsInput() bool {
	return a.Direction&DIR_IN > 0
}
func (a Argument) IsOutput() bool {
	return a.Direction&DIR_OUT > 0
}

// Should check for Associative Array (when using INDEX BY)
func (a Argument) IsNestedTable() bool {
	if a.Type == "TABLE" && a.IndexBy == "" {
		return true
	}

	return false
}

// normalizeTypeName cleans up the "owner.name.subname@link" type name built by
// ParseArgumentsIter. The empty components that USER_ARGUMENTS leaves for
// schema-level types survive as doubled/trailing dots (e.g. "MMB..BASIC_TYPEREC"
// or "BRUNO_OWNER.RO_MMB_BASIC_TYPETAB."), which are not valid Oracle names.
func normalizeTypeName(typeName string) string {
	if typeName != "" && typeName[len(typeName)-1] == '@' {
		typeName = typeName[:len(typeName)-1]
	}
	for strings.Contains(typeName, "..") {
		typeName = strings.ReplaceAll(typeName, "..", ".")
	}
	return strings.TrimSuffix(typeName, ".")
}

func NewArgument(name, dataType, plsType, typeName, dirName string, dir direction,
	charset, indexBy string, precision, scale uint8, charlength uint) Argument {

	name = strings.ToLower(name)
	typeName = normalizeTypeName(typeName)

	if dirName != "" {
		switch dirName {
		case "IN/OUT":
			dir = DIR_INOUT
		case "OUT":
			dir = DIR_OUT
		default:
			dir = DIR_IN
		}
	}
	if dir < DIR_IN {
		dir = DIR_IN
	}

	arg := Argument{
		Name: name, Type: dataType,
		PlsType:  NewPlsType(plsType, precision, scale),
		TypeName: typeName, Direction: dir,
		Precision: precision, Scale: scale, Charlength: charlength,
		Charset: charset, IndexBy: indexBy,
		mu: new(sync.Mutex),
	}
	if arg.ora == "" {
		// user_arguments.pls_type is NULL for composite types (and the legacy
		// CSV export therefore leaves the column empty). Fall back to the data
		// type so a record/table/ref-cursor argument is still usable; the
		// elements/fields carry their own concrete PL/SQL types.
		switch arg.Type {
		case "PL/SQL RECORD", "OBJECT", "TABLE", "PL/SQL TABLE", "REF CURSOR":
			arg.PlsType = NewPlsType(arg.Type, precision, scale)
		}
	}
	if arg.ora == "" {
		panic(fmt.Sprintf("empty PLS type of %#v", arg))
	}
	switch arg.Type {
	case "PL/SQL PLS INTEGER":
		arg.Type = "PLS_INTEGER"
	case "PL/SQL BINARY INTEGER":
		arg.Type = "BINARY_INTEGER"
	case "PL/SQL RECORD", "OBJECT":
		arg.Flavor = FLAVOR_RECORD
		arg.RecordOf = make([]NamedArgument, 0, 1)
	case "TABLE", "PL/SQL TABLE", "REF CURSOR":
		arg.Flavor = FLAVOR_TABLE
	}

	switch arg.Type {
	case "CHAR", "NCHAR", "VARCHAR", "NVARCHAR", "VARCHAR2", "NVARCHAR2",
		"RAW":
		if arg.Charlength == 0 {
			if arg.Type == "RAW" {
				arg.Charlength = DefaultMaxRAWLength
			} else if strings.Contains(arg.Type, "VAR") {
				arg.Charlength = DefaultMaxVARCHARLength
			} else {
				arg.Charlength = DefaultMaxCHARLength
			}
		}
		arg.AbsType = fmt.Sprintf("%s(%d)", arg.Type, arg.Charlength)
	case "NUMBER":
		if arg.Scale > 0 {
			arg.AbsType = fmt.Sprintf("NUMBER(%d, %d)", arg.Precision, arg.Scale)
		} else if arg.Precision > 0 {
			arg.AbsType = fmt.Sprintf("NUMBER(%d)", arg.Precision)
		} else {
			arg.AbsType = "NUMBER"
		}
	case "PLS_INTEGER", "BINARY_INTEGER":
		arg.AbsType = "INTEGER(10)"
	default:
		arg.AbsType = arg.Type
	}
	return arg
}

func UnoCap(text string) string {
	i := strings.Index(text, "_")
	if i <= 0 {
		return capitalize(text)
	}
	return strings.ToUpper(text[:i]) + "_" + strings.ToLower(text[i+1:])
}
