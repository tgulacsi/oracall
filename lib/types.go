// Copyright 2017, 2021 Tamás Gulácsi
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oracall

import (
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"strconv"
	"strings"
)

type PlsType struct {
	ora              string
	Precision, Scale uint8
}

func (arg PlsType) String() string { return arg.ora }

// NewArg returns a new argument to ease arument conversions.
func NewPlsType(ora string, precision, scale uint8) PlsType {
	return PlsType{ora: ora, Precision: precision, Scale: scale}
}

// FromOra retrieves the value of the argument with arg type, from src variable to dst variable.
func (arg PlsType) FromOra(dst, src, varName string) string {
	if varName != "" {
		switch arg.ora {
		case "DATE", "TIMESTAMP":
			return fmt.Sprintf("%s = %s.Timestamp()", dst, varName)
		}
	}
	argOra := arg.ora
	switch argOra {
	case "BLOB":
		if varName != "" {
			return fmt.Sprintf("if %s.Reader != nil { if %s, err = io.ReadAll(%s.Reader); err != nil { return } } else { %s = nil }", varName, dst, varName, dst)
		}
		return fmt.Sprintf("%s = godror.Lob{Reader: bytes.NewReader(%s)}", dst, src)
	case "CLOB":
		if varName != "" {
			return fmt.Sprintf("if %s.Reader != nil { var b strings.Builder; if _, err = io.Copy(&b, %s.Reader); err != nil { return }; %s = b.String() } else { %s = \"\" }", varName, varName, dst, dst)
		}
		return fmt.Sprintf("%s = godror.Lob{IsClob:true, Reader: strings.NewReader(%s)}", dst, src)
	case "DATE", "TIMESTAMP":
		return fmt.Sprintf("%s = timestamppb.New(%s)", dst, src)
	case "PLS_INTEGER", "PL/SQL PLS INTEGER":
		return fmt.Sprintf("%s = int32(%s)", dst, src)
	case "NUMBER":
		if arg.Precision < 19 {
			typ := goNumType(arg.Precision, arg.Scale)
			if typ == "godror.Number" {
				typ = "string"
			}
			return fmt.Sprintf("%s = %s(%s)", dst, typ, src)
		}
		return fmt.Sprintf("%s = string(%s)", dst, src)

	case "":
		panic(fmt.Sprintf("empty \"ora\" type: %#v", arg))
	}
	return fmt.Sprintf("%s = %s // %s fromOra", dst, src, arg.ora)
}

func (arg PlsType) GetOra(src, varName string) string {
	switch arg.ora {
	case "DATE":
		if varName != "" {
			return fmt.Sprintf("%s.Format(time.RFC3339)", varName)
		}
		return fmt.Sprintf("custom.AsTimestamp(%s)", src)

	case "NUMBER":
		if varName != "" {
			//return fmt.Sprintf("string(%s.(godror.Number))", varName)
			return fmt.Sprintf("custom.AsString(%s)", varName)
		}
		//return fmt.Sprintf("string(%s.(godror.Number))", src)
		return fmt.Sprintf("custom.AsString(%s)", src)
	}
	return src
}

// ToOra adds the value of the argument with arg type, from src variable to dst variable.
func (arg PlsType) ToOra(dst, src string, dir direction) (expr string, variable string) {
	dstVar := mkVarName(dst)
	var inTrue string
	if dir.IsInput() {
		inTrue = ",In:true"
	}
	argOra := arg.ora
	if argOra == "NUMBER" && arg.Precision != 0 && arg.Precision < 10 && arg.Scale == 0 {
		argOra = "PLS_INTEGER"
	}
	np := strings.TrimPrefix(src, "&")
	switch argOra {
	case "DATE":
		if dir.IsOutput() {
			if !strings.HasPrefix(dst, "params[") {
				return fmt.Sprintf(`%s = %s.AsTime()`, dst, np), ""
			}
			return fmt.Sprintf(`if %s == nil { %s = &timestamppb.Timestamp{} }
				%s = sql.Out{Dest:%s%s}`,
					np, np,
					dst, strings.TrimPrefix(src, "&"), inTrue,
				),
				""
		}
		return fmt.Sprintf(`%s = custom.AsTime(%s) // toOra D`, dst, np), ""

	case "PLS_INTEGER", "PL/SQL PLS INTEGER":
		if src[0] != '&' {
			if NumberAsString {
				return fmt.Sprintf("%s = godror.Number(%s)", dst, src), ""
			}
			return fmt.Sprintf("var %s sql.NullInt32; if %s != 0 { %s.Int32, %s.Valid = int32(%s), true }; %s = int32(%s.Int32)", dstVar, src, dstVar, dstVar, src, dst, dstVar), dstVar
		}
	case "NUMBER":
		if src[0] != '&' {
			if NumberAsString {
				return fmt.Sprintf("%s = godror.Number(%s)", dst, src), ""
			}
			return fmt.Sprintf("%s := %s(%s); %s = %s", dstVar, goNumType(arg.Precision, arg.Scale), src, dst, dstVar), dstVar
		}
	case "BLOB", "CLOB":
		reader := "bytes.NewReader(" + np + ")"
		if argOra == "CLOB" {
			reader = "strings.NewReader(" + np + ")"
		}
		literal := "godror.Lob{IsClob:" + strconv.FormatBool(argOra == "CLOB")
		if dir.IsInput() {
			literal += ", Reader:" + reader
		}
		literal += "}"
		if dir.IsOutput() {
			return fmt.Sprintf("%s := %s; %s = sql.Out{Dest:&%s%s}", dstVar, literal, dst, dstVar, inTrue), dstVar
		}
		return dst + " = " + literal, ""
	}
	if dir.IsOutput() && !(strings.HasSuffix(dst, "]") && !strings.HasPrefix(dst, "params[")) {
		if arg.ora == "NUMBER" {
			if goNumType(arg.Precision, arg.Scale) == "godror.Number" {
				return fmt.Sprintf("%s = sql.Out{Dest:(*%s)(unsafe.Pointer(%s))%s} // NUMBER(%d,%d)",
					dst, goNumType(arg.Precision, arg.Scale), src, inTrue, arg.Precision, arg.Scale), ""
			}
			return fmt.Sprintf("%s = sql.Out{Dest:%s%s} // NUMBER(%d,%d)",
				dst, src, inTrue, arg.Precision, arg.Scale), ""
		}
		return fmt.Sprintf("%s = sql.Out{Dest:%s%s} // %s", dst, src, inTrue, arg.ora), ""
	}
	return fmt.Sprintf("%s = %s // %s", dst, src, arg.ora), ""
}

func mkVarName(dst string) string {
	h := fnv.New64()
	io.WriteString(h, dst)
	var raw [8]byte
	var enc [8 * 2]byte
	hex.Encode(enc[:], h.Sum(raw[:0]))
	return fmt.Sprintf("var_%s", enc[:])
}

func ParseDigits(s string, precision, scale int) error {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if s[0] == '-' || s[0] == '+' {
		s = s[1:]
	}
	var dotSeen bool
	bucket := precision
	if precision == 0 && scale == 0 {
		bucket = 38
	}
	for _, r := range s {
		if !dotSeen && r == '.' {
			dotSeen = true
			if !(precision == 0 && scale == 0) {
				bucket = scale
			}
			continue
		}
		if '0' <= r && r <= '9' {
			bucket--
			if bucket < 0 {
				return fmt.Errorf("want NUMBER(%d,%d), has %q", precision, scale, s)
			}
		} else {
			return fmt.Errorf("want number, has %c in %q", r, s)
		}
	}
	return nil
}

func goNumType(precision, scale uint8) string {
	if precision >= 19 || precision == 0 || scale != 0 {
		return "godror.Number"
	}
	if scale != 0 {
		if precision < 10 {
			return "float32"
		}
		return "float64"
	}
	if precision < 10 {
		return "int32"
	}
	return "int64"
}

// QueryError holds a query with a (hopefully parsed) error with line info.
type QueryError struct {
	err          error
	query, line  string
	code, lineNo int
}

func (qe *QueryError) Error() string {
	if qe == nil {
		return ""
	}
	if qe.lineNo != 0 {
		return fmt.Sprintf("ORA-%05d: %s: %+v\nline[%d]: %s", qe.code, qe.query, qe.err, qe.lineNo, qe.line)
	}
	return fmt.Sprintf("ORA-%05d: %s: %+v", qe.code, qe.query, qe.err)
}
func (qe *QueryError) Unwrap() error {
	if qe == nil {
		return nil
	}
	return qe.err
}
func (qe *QueryError) Code() int {
	if qe == nil {
		return 0
	}
	return qe.code
}
func (qe *QueryError) LineNo() int {
	if qe == nil {
		return 0
	}
	return qe.lineNo
}
func (qe *QueryError) Line() string {
	if qe == nil {
		return ""
	}
	return qe.line
}

// NewQueryError wraps the error, parsing the error line number if possible.
func NewQueryError(qry string, err error) *QueryError {
	if err == nil {
		return nil
	}
	qe := QueryError{query: qry, err: err}
	var ec interface {
		Code() int
		error
	}
	var errS string
	if errors.As(err, &ec) && ec != nil {
		qe.code = ec.Code()
		errS = ec.Error()
	} else {
		errS = err.Error()
	}
	var lines []string
	if parts := strings.Split(errS, "."); len(parts) != 0 {
		for i := len(parts) - 1; i >= 0; i-- {
			if j := strings.LastIndexByte(parts[i], ' '); j >= 0 {
				if line, err := strconv.Atoi(parts[i][j+1:]); err == nil {
					if lines == nil {
						lines = strings.Split(qry, "\n")
					}
					if line < len(lines) {
						qe.lineNo, qe.line = line, lines[line-1]
						break
					}
				}
			}
		}
	}
	return &qe
}

// vim: set fileencoding=utf-8 noet:
