# OraCall for ttrpc

OraCall generates Go clients and Oracle stored-procedure handlers for [containerd/ttrpc](https://github.com/containerd/ttrpc). Regular procedures use unary RPCs. Procedures with an output REF CURSOR use a server stream of protobuf messages.

## Build and generate

Install Go 1.27 and `protoc`, then run these commands from this checkout.

```sh
go install google.golang.org/protobuf/cmd/protoc-gen-go github.com/containerd/ttrpc/cmd/protoc-gen-go-ttrpc
export PATH="$(go env GOPATH)/bin:$PATH"   # use GOBIN here if configured
go build -o ./oracall .
./oracall call -base-dir="$PWD/gen" -pb-out=example.org/api -db-out=example.org/store \
    -connect="$DSN" 'MY_PKG.%'
```

The example writes `api.proto`, `api.pb.go` (messages) and `api_ttrpc.pb.go` (RPCs) under `gen/example.org/api`. The database implementation goes under `gen/example.org/store`. Use your application's Go import paths for the two output flags. For procedures with tag annotations, make `github.com/tgulacsi/oracall/orasrv/tag.proto` available under the base directory or the current directory for protoc. Applications using a local checkout of this version should point their `github.com/tgulacsi/oracall` module replacement at that checkout. When using a separate main module, copy the `github.com/peterbourgon/ff/v4` replacement from this repository's go.mod as well.

## Serve and call

Listen on a Unix domain socket in a directory accessible to the intended clients. Any process that can connect can call the service.

```go
listener, err := net.Listen("unix", socketPath)
if err != nil {
    return err
}
defer listener.Close()
svc := store.NewServer(db, logger, nil)
server, err := ttrpc.NewServer()
if err != nil {
    return err
}
defer server.Close()
api.RegisterApiService(server, svc)
return server.Serve(ctx, listener)
```

The client wraps a connected `net.Conn`. For the included ECHO fixture, the call is:

```go
conn, err := net.Dial("unix", socketPath)
if err != nil {
    return err
}
transport := ttrpc.NewClient(conn)
defer transport.Close()
client := api.NewApiClient(transport)
reply, err := client.Echo(ctx, &api.Echo_Input{Value: "árvíz"})
```

For a cursor method, call `stream, err := client.ListRows(ctx, req)` and read batches with `stream.Recv()` until `io.EOF`. Any other receive error is the RPC failure.

### BLOB and CLOB calls

For a procedure with a top-level BLOB or CLOB input, output, IN OUT parameter, or function return, the generator adds a bidirectional RPC with a `Chunked` suffix. For example, the fixture's `TRANSFER` procedure generates `Transfer` and `TransferChunked`. Use the chunked method when a value can exceed one ttrpc frame.

```go
// Import "github.com/tgulacsi/oracall/lob".
stream, err := client.TransferChunked(ctx)
if err != nil {
    return err
}
var out api.Transfer_Output
return lob.Call(stream, &api.Transfer_Input{
    Data: blobBytes, TextValue: clobText, Label: "payload",
}, &out)
```

The generated schema marks the LOB fields. The helpers send ordinary arguments in a single header, then send each LOB by protobuf field name in pieces of up to 1 MiB (1,048,576 bytes). A CLOB travels as UTF-8 bytes, with validation after reassembly. Empty LOBs use the original protobuf field defaults. For a cursor result, use `lob.SendMessage(stream.Send, input)`, check `stream.CloseSend()`, then call `lob.ReceiveMessage(stream.Recv, output)` for each batch until `io.EOF`.

Chunking applies to the socket transfer. The Oracle wrapper and typed client helpers materialize complete parameter values in memory. Nested LOBs in records, collections, or cursor rows remain part of their containing header, which must fit one ttrpc frame.

### Migrating a gRPC service

- Regenerate both endpoints and remove the old `*_grpc.pb.go` files from their generated packages. The protobuf messages and Oracle binds carry the same data, but the wire protocol changes.
- Replace `orasrv.GRPCServer` with `ttrpc.NewServer`. Request logging, the service timeout, and Oracle error mapping run at the generated method boundary.
- ttrpc v1.2.10's Go streaming client omits outgoing metadata and the client deadline from its opening frame. The server-side `orasrv.Timeout` applies to cursor calls.
- ttrpc limits each frame payload to 4 MiB. Use the chunked RPC for large top-level LOBs. The gRPC transport settings and gzip negotiation do not carry over.

### Test without Oracle

Run `testdata/ttrpc/test.sh` from the checkout. It builds both protoc plugins, generates the Go packages from CSV metadata, and exercises a unary IN/OUT parameter and a multi-batch cursor over ttrpc. A small database/sql driver supplies the OUT binds and rows.

# How does it work?
## 1. read stored procedures' definitions from the database
First, it reads the functions, procedures' names and their arguments' types from
the given database with the following query:

    SELECT object_id, subprogram_id, package_name, object_name,
           data_level, sequence, argument_name, in_out,
           data_type, data_precision, data_scale, character_set_name,
           pls_type, char_length, type_owner, type_name, type_subname, type_link
      FROM user_arguments
      ORDER BY object_id, subprogram_id, SEQUENCE;

So the argument's type must be readable in `user_arguments`!
For a `SYS_REFCURSOR` (returning a cursor, a query's result set in Oracle parlance),
you have to specialize the type for the returned columns -- see below.

## 2. Generate the Go handlers, protobuf messages and ttrpc service

# Restrictions
Supported types:
  * PL/SQL simple types
  * PL/SQL record types (defined at stored package level)
  * PL/SQL associative arrays, but just "INDEX BY BINARY_INTEGER" and this arrays
  must be one of the previously supported types (but not arrays!)
  'Cause of OCI restrictions, these arrays must be indexed from 1.
  * cursors.

## Tweaks
If you have a package with mixed content, you can force oracall to ignore them
either by

  * specify command-line flag: `-private pkg.func_to_be_ignored,pkg2.other_private`
  * or add a comment: `--oracall:private func_to_be_ignored` to the package header.

The latter can be used to implement two other hacks:

  1. *rename* a function (if you have a non-oracall-compliant and a replacement, and have to keep both):
     `--oracall:rename non_compliant => compliant
  2. *replace* a function's innards with another function getting and receiving xml as CLOB:
     `--oracall:replace non_compliant_complex => xml_replacement`
	 and this will create the `non_compliant_complex` function's call type in the protobuf file
	 (so this will look like the original complex function), but will call the `xml_replacement`
	 function with the protobuf serialized to XML, and deserialized from the returned XML.


## REF_CURSOR
For example for

    FUNCTION ret_cur(p_id IN INTEGER) RETURN SYS_REFCURSOR IS
	  v_cur SYS_REFCURSOR;
	BEGIN
	  OPEN v_cur FOR
	    SELECT state, amount FROM table;
	  RETURN v_cur;
	END;

You'll have to define the type in the package HEAD:

    TYPE state_amount_rec_typ IS RECORD (state table.state%TYPE, amount table.amount%TYPE);
	TYPE state_amount_cur_typ IS REF CURSOR RETURN state_amount_rec_typ;

Then only change the type in the BODY:

    FUNCTION ret_cur(p_id IN INTEGER) RETURN state_amount_cur_typ IS
	  v_cur state_amount_cur_typ;
	BEGIN
	  OPEN v_cur FOR
	    SELECT state, amount FROM table;
	  RETURN v_cur;
	END;

TL;DR; oracall needs "strongly typed" REF CURSOR - see http://www.dba-oracle.com/plsql/t_plsql_cursor_variables.htm for example!
