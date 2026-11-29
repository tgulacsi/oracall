// SPDX-License-Identifier: AGPL-3.0-or-later
package oracall

import (
	"fmt"
	"io"
	"strings"
)

func (a Argument) isLOB() bool { return a.Type == "BLOB" || a.Type == "CLOB" }

// HasLOB reports whether the RPC has a top-level BLOB or CLOB parameter or return value.
func (f Function) HasLOB() bool {
	for _, a := range f.Args {
		if a.isLOB() {
			return true
		}
	}
	return f.Returns != nil && f.Returns.isLOB()
}

func (f Function) writeLobMethod(w io.Writer, pkg, prefix string) {
	name := f.name
	if f.alias != "" {
		name = f.alias
	}
	name = CamelCase(dot2D.Replace(strings.ToLower(name)))
	stream := prefix + CamelCase(pkg) + "_" + name
	input := prefix + CamelCase(f.getStructName(false, false))
	output := prefix + CamelCase(f.getStructName(true, false))
	fmt.Fprintf(w, `
func (s *oracallServer) %[1]sChunked(ctx context.Context, stream %[2]sChunkedServer) error {
	var input %[3]s
	if err := lob.ReceiveMessage(stream.Recv, &input); err != nil {if err==io.EOF{return io.ErrUnexpectedEOF}; return err}
	if _, err := stream.Recv(); err != io.EOF {
		if err == nil {return errors.New("unexpected second LOB request")}
		return err
	}
`, name, stream, input)
	if !f.HasCursorOut() {
		fmt.Fprintf(w, `output, err := s.%s(ctx, &input)
		if err != nil { return err }
		return lob.SendMessage(stream.Send, output)
}
`, name)
		return
	}
	fmt.Fprintf(w, `return s.%[1]s(ctx, &input, &lob%[1]sStream{%[2]sChunkedServer: stream})
}
`, name, CamelCase(pkg)+"_"+name)
	// Use an explicitly named field: the embedded interface also supplies the
	// raw SendMsg/RecvMsg methods required by ttrpc.StreamServer.
	adapter := "lob" + name + "Stream"
	fmt.Fprintf(w, "type %s struct { %sChunkedServer }\n", adapter, stream)
	fmt.Fprintf(w, "func (s *%s) Send(output *%s) error {return lob.SendMessage(s.%sChunkedServer.Send, output)}\n", adapter, output, CamelCase(pkg)+"_"+name)
}
