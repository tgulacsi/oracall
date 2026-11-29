// SPDX-License-Identifier: AGPL-3.0-or-later
package transport_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"github.com/godror/godror"
	"github.com/tgulacsi/oracall/lob"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"

	"example.org/api"
	"example.org/store"
	"github.com/containerd/ttrpc"
	"github.com/tgulacsi/oracall/orasrv"
)

func TestRoundTrip(t *testing.T) {
	ctx := t.Context()
	db := sql.OpenDB(connector{})
	defer db.Close()
	svc := store.NewServer(db, orasrv.NewT(t), nil)
	srv, err := ttrpc.NewServer()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	api.RegisterApiService(srv, svc)
	conn, serverConn := net.Pipe()
	lis := &pipeListener{pending: make(chan net.Conn, 1), done: make(chan struct{})}
	lis.pending <- serverConn
	defer lis.Close()
	go srv.Serve(ctx, lis)
	wire := ttrpc.NewClient(conn)
	defer wire.Close()
	client := api.NewApiClient(wire)
	reply, err := client.Echo(ctx, &api.Echo_Input{Value: "árvíz"})
	if err != nil || reply.GetValue() != "árvíz!" {
		t.Fatalf("Echo returned %v, %v", reply, err)
	}
	stream, err := client.ListRows(ctx, &api.ListRows_Input{})
	if err != nil {
		t.Fatal(err)
	}
	var rows, batches int
	for {
		reply, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		batches++
		for _, row := range reply.RowsOut {
			if row.Label != strconv.Itoa(rows) {
				t.Fatalf("row %d: %q", rows, row.Label)
			}
			rows++
		}
	}
	if rows != rowCount || batches < 2 {
		t.Fatalf("received %d rows in %d batches", rows, batches)
	}
	t.Run("LOB", func(t *testing.T) {
		for _, size := range []int{0, 1, lob.ChunkSize - 1, lob.ChunkSize, lob.ChunkSize + 1, 5*lob.ChunkSize + 7} {
			req := &api.Transfer_Input{
				Data:      bytes.Repeat([]byte{0xff}, size),
				TextValue: strings.Repeat("x", size) + "ő🙂",
				Label:     "payload",
			}
			if size > lob.ChunkSize {
				req.TextValue = strings.Repeat("x", lob.ChunkSize-1) + "ő" + strings.Repeat("🙂", size/4)
			}
			stream, err := client.TransferChunked(ctx)
			if err != nil {
				t.Fatal(err)
			}
			err = lob.SendMessage(stream.Send, req)
			if err != nil {
				t.Fatal(err)
			}
			if err = stream.CloseSend(); err != nil {
				t.Fatal(err)
			}
			var out api.Transfer_Output
			err = lob.ReceiveMessage(stream.Recv, &out)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(out.Data, append(req.Data, 0)) || out.TextValue != req.TextValue+"!" {
				t.Fatalf("LOB mismatch for size %d", size)
			}
			if _, err = stream.Recv(); err != io.EOF {
				t.Fatalf("terminal status = %v", err)
			}
		}
	})

	t.Run("separate IN and OUT", func(t *testing.T) {
		stream, err := client.ConvertLobChunked(ctx)
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Repeat("árvíz", 1<<20)
		var out api.ConvertLob_Output
		if err = lob.Call(stream, &api.ConvertLob_Input{SourceText: text}, &out); err != nil {
			t.Fatal(err)
		}
		if string(out.DestBytes) != text {
			t.Fatal("BLOB differs from input CLOB")
		}

	})
	t.Run("LOB and cursor", func(t *testing.T) {
		stream, err := client.ListWithBlobChunked(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = lob.SendMessage(stream.Send, &api.ListWithBlob_Input{FilterData: []byte("filter")}); err != nil {
			t.Fatal(err)
		}
		if err = stream.CloseSend(); err != nil {
			t.Fatal(err)
		}
		var rows int
		for {
			var out api.ListWithBlob_Output
			if err = lob.ReceiveMessage(stream.Recv, &out); err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			rows += len(out.RowsOut)
		}
		if rows != rowCount {
			t.Fatalf("got %d rows", rows)
		}
	})

}

// Stand in for Oracle at the database/sql boundary. Both generated RPC endpoints,
// the PL/SQL wrappers, OUT binds, and cursor batching run as in the application.
const rowCount = 1025

type connector struct{}
type dbConn struct{}
type stmt struct{}
type tx struct{}
type cursor struct{ index int }

func (connector) Driver() driver.Driver                        { return connector{} }
func (connector) Open(string) (driver.Conn, error)             { return dbConn{}, nil }
func (connector) Connect(context.Context) (driver.Conn, error) { return dbConn{}, nil }
func (dbConn) Prepare(string) (driver.Stmt, error)             { return stmt{}, nil }
func (dbConn) Close() error                                    { return nil }
func (dbConn) Begin() (driver.Tx, error)                       { return tx{}, nil }
func (dbConn) CheckNamedValue(*driver.NamedValue) error        { return nil }
func (tx) Rollback() error                                     { return nil }
func (tx) Commit() error                                       { return nil }
func (stmt) NumInput() int                                     { return -1 }
func (stmt) Close() error                                      { return nil }
func (stmt) Query([]driver.Value) (driver.Rows, error)         { return nil, errors.New("unexpected query") }
func (stmt) Exec(args []driver.Value) (driver.Result, error) {
	if in, ok := args[0].(godror.Lob); ok {
		out := args[1].(sql.Out)
		if out.In {
			return nil, errors.New("expected OUT bind")
		}
		if rows, ok := out.Dest.(*driver.Rows); ok {
			*rows = &cursor{}
			return driver.RowsAffected(0), nil
		}
		if !in.IsClob {
			return nil, errors.New("expected CLOB input")
		}
		out.Dest.(*godror.Lob).Reader = in.Reader
		return driver.RowsAffected(0), nil
	}
	switch dest := args[0].(sql.Out).Dest.(type) {
	case *string:
		*dest += "!"
	case *godror.Lob:
		for _, arg := range args[:2] {
			out := arg.(sql.Out)
			if !out.In {
				return nil, errors.New("missing IN OUT bind")
			}
			l := out.Dest.(*godror.Lob)
			data, err := io.ReadAll(l.Reader)
			if err != nil {
				return nil, err
			}
			if l.IsClob {
				data = append(data, '!')
			} else {
				data = append(data, 0)
			}
			l.Reader = bytes.NewReader(data)
		}
		if args[2] != "payload" {
			return nil, errors.New("lost scalar input")
		}
	case *driver.Rows:
		*dest = &cursor{}
	default:
		return nil, fmt.Errorf("unexpected bind destination %T", dest)
	}
	return driver.RowsAffected(0), nil
}
func (*cursor) Columns() []string { return []string{"LABEL"} }
func (*cursor) Close() error      { return nil }
func (c *cursor) Next(values []driver.Value) error {
	if c.index == rowCount {
		return io.EOF
	}
	values[0] = strconv.Itoa(c.index)
	c.index++
	return nil
}

// A one-connection listener exercises the wire protocol without binding a socket.
type pipeListener struct {
	pending chan net.Conn
	done    chan struct{}
	once    sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.pending:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *pipeListener) Close() error { l.once.Do(func() { close(l.done) }); return nil }
func (*pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "pipe", Net: "pipe"} }
