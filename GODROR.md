# Missing / broken godror features found while binding Oracle Objects

Observed on 2026-11-15 with the pinned module

    github.com/godror/godror v0.52.1-0.20261115084218-b30c2bcf94e2

against Oracle Database Free 23 (`FREEPDB1`, schema `DEMO`). The previous
revision of this note was observed on 2026-11-14 with
`v0.51.6-0.20261108103743-d5815217c841`; see
[Changes since the previous revision](#changes-since-the-previous-revision).
Line numbers refer to the pinned module. Every item below was reproduced with
the fixture in [Appendix: fixture](#appendix-fixture); nothing here is inferred
from docs.

Context: OraCall generates Go types that implement godror's object interfaces so
that PL/SQL records/collections can be bound directly instead of through the
flattening PL/SQL shim. The "works" items are already exercised by
`lib/objects/nested_bind_test.go` (`TestNestedBindE2E`).

## Summary

| # | Symptom | Impact | Severity |
| - | --- | --- | --- |
| 1 | Table-of-table (collection of collection) cannot be bound: `ORA-30757` | Nested collections unusable as arguments | High |
| 2 | Object-valued attribute of a PL/SQL `RECORD` cannot be set: `ORA-21602` | A record containing a record can only be bound by assembling it in the statement (no single-object bind) | High |
| 3 | Pointer args are dereferenced before interface dispatch | `ObjectWriter`/`ObjectScanner`/`driver.Valuer` must use value receivers; zero `*ObjectCollection` OUT panics (see gap 4) | Medium (footgun) |
| 4 | Untyped OUT destinations fail or crash: `*godror.Object` → `DPI-1021`, `*godror.ObjectCollection` → panic | Confusing error / crash; needs a pre-typed object, `ObjectScanner` or `ObjectWriter` | Medium |
| 5 | ~~No index-preserving API for associative arrays~~ | **Fixed in the pinned version**: `ObjectCollection.Indexes()` and `SetItem(key, *Data)` preserve sparse/non-1 keys | — |

## Changes since the previous revision

Between `v0.51.6-0.20261108103743-d5815217c841` and the pinned
`v0.52.1-0.20261115084218-b30c2bcf94e2`:

- **ODPI-C v26.1.0-b1** (in godror v0.52.0; includes a fix for
  [oracle/odpi#213](https://github.com/oracle/odpi/issues/213)).
- **Gap 5 is fixed driver-side** (details below): `ObjectCollection.Indexes()`
  now yields every index (the old implementation read `First`, then `Next`, and
  yielded at most the second index), `ObjectCollection.Items()` was added, and
  `SetItem(key, *Data)` creates arbitrary indexes.
- **Object lifecycle fixes** that matter for reused statements and row scans:
  `Object.Close` no longer clears an object that was derived from a parent
  (`dependsOnObj`), so closing a collection element/attribute object no longer
  destroys the parent; `wrapObject` reuses the connection's cached `ObjectType`
  instead of creating a new one per row; `AsMap`/`AsMapSlice`/`ToJSON` close the
  sub-objects they materialize.
- **`setOutObject`** (`stmt.go`, 3308) stores an OUT object without releasing
  the destination's object when it is the same handle, so a statement that is
  executed again (or an IN OUT bind) no longer invalidates its destination.
- **`Data` safety/error propagation** (`data.go`): `keepAlive` pins Go memory
  that `dpiData.value` points to (the GC cannot see the C union), `varRef` ties
  `NewData` buffers to the `dpiVar`, and `Data.err` makes a failed `SetTime`
  surface through `SetAttribute`/`AppendData`/`SetItem` instead of writing NULL.
- **Unsupported attribute types** (REF, for example) now return
  `ErrNotSupported` from `GetAttribute`/`SetAttribute`/`GetItem` instead of
  failing with an obscure typecode error.

None of this changes gaps 1–4; each was re-verified against the pinned version.

## 1. Table-of-table cannot be bound (ORA-30757)

**Symptom.** A client-built value of `NUM_TT_TT` (`TABLE OF NUM_TT INDEX BY
PLS_INTEGER`) can be built and read back entirely client-side, but as soon as it
is bound to a statement the call fails:

    P_NUM_TT_TT: ORA-30757: cannot access type information

The same happens whether the IN value is passed as `*godror.Object`,
`godror.ObjectCollection{Object: o}`, or through an `ObjectWriter`. A
single-level collection (`NUM_TT`) and a table of records (`REC_TAB`) bind fine on
the same connection, with the same call style. Re-verified with the pinned
version.

**Repro.**

```go
ttOT, _ := godror.GetObjectType(ctx, db, "DEMO.ORACALL_NEST.NUM_TT_TT")
outer, _ := ttOT.NewObject()
inner, _ := ttOT.CollectionOf.NewObject()   // NUM_TT
var d godror.Data
d.Set(int64(11)); inner.Collection().AppendData(&d)
d.Set(int64(22)); inner.Collection().AppendData(&d)
outer.Collection().AppendObject(inner)

// any of these fails:
_, err := db.ExecContext(ctx, "BEGIN ORACALL_NEST.P_NUM_TT_TT(:1, :2); END;",
    outer, sql.Out{Dest: outTypedObject})          // ORA-30757
_, err  = db.ExecContext(ctx, "BEGIN ORACALL_NEST.P_NUM_TT_TT(:1, :2); END;",
    godror.ObjectCollection{Object: outer}, sql.Out{Dest: outTypedObject}) // ORA-30757
```

**Suspicious metadata (probable root cause).** The element type of the *inner*
collection is wrong. On this fixture:

```go
ttOT.FullName()                            // DEMO.ORACALL_NEST.NUM_TT_TT
ttOT.CollectionOf.FullName()               // DEMO.ORACALL_NEST.NUM_TT     (ok)
ttOT.CollectionOf.CollectionOf.FullName()  // DEMO.NUM_TT                  (wrong: scalar element)
```

`NUM_TT`'s element is `NUMBER`, so the third line should be a scalar type, not
an `OBJECT` named after the parent. The name is copied in `ObjectType.init`
(`obj.go`, 1382; fallback at 1415):

```go
if t.CollectionOf, err = objectTypeFromDataTypeInfo(t.drv, info.elementTypeInfo, cache); err != nil {
    return err
}
if t.CollectionOf.Name == "" {
    t.CollectionOf.Schema = t.Schema
    t.CollectionOf.Name = t.Name     // <- non-object element inherits parent name
}
```

`objectTypeFromDataTypeInfo` / `ObjectType.fromDataTypeInfo` (`obj.go`, 1494)
only fill `Schema`/`Name`/`PackageName` from `dpiObjectType_getInfo` when
`typ.objectType != nil`; for scalar element type info the handle is nil, so
`init` returns early (`if d == nil { return nil }`) and the element is left with
an empty name, which the caller then overwrites with the parent's.

Also note that godror's own `z_plsql_types_test.go` skips ORA-30757 in the
`Table IN` / `Table OUT` subtests (650 and 699), so this error class is
already known to affect table binds.

**Suggested fix.** Build element `ObjectType`s from `dpiDataTypeInfo` without
inventing a name: keep the scalar type identity (`OracleTypeNum`,
`NativeTypeNum`) and leave `Schema`/`Name` empty, or resolve object-typed
elements through `dpiConn_getObjectType` with the element's full
(`schema/package/name`) identity. Then test a collection-of-collection IN and OUT
against a package-level `TYPE num_tt_tt IS TABLE OF num_tt INDEX BY PLS_INTEGER`.

**Workaround in OraCall.** None. Every direct variant was tried on one pinned
connection: the inner collection created from `outer.CollectionOf` or from an
independent `GetObjectType`, appended with `AppendObject` or `AppendData`, the
outer passed as `*godror.Object` or `ObjectCollection`, with a typed OUT object
or an `ObjectScanner` — all fail with ORA-30757. Client-side
`WriteObject`/`Scan` of nested collections is covered by
`TestBind/table_of_table`; `TestDirectBind/table_of_table` skips ORA-30757. A
collection of records whose elements contain records is in the same class: the
elements cannot be written as objects (gap 2) and cannot be assembled per
element without data-dependent bind counts.

## 2. Object-valued attribute of a PL/SQL RECORD cannot be set (ORA-21602)

**Symptom.** Writing a record that contains another record fails at the parent
attribute:

    SetAttribute INNER: dpiObject_setAttributeValue NativeTypeNum=3009
      ObjectType=DEMO.ORACALL_NEST.INNER_R
      typeInfo={oracleTypeNum:2023 defaultNativeTypeNum:3009 ociTypeCode:250 ...}:
      ORA-21602: OCI-21602: operation does not support the specified typecode

Re-verified with the pinned version: identical error. The new `Data.err` and
`ErrNotSupported` checks in `SetAttribute` do not change it.

**What works on the same connection/fixture:**

- scalar attributes of a PL/SQL `RECORD` (`o.SetAttribute("ID", &d)`),
- collection-valued attributes of a record, both `NUMS num_tt` and
  `RECS rec_tab` (build with `attr.ObjectType.NewCollection()`, then
  `data.SetObject(coll.Object)`),
- **reading** the same nested record attribute (`GetAttribute` →
  `data.GetObject()` → sub-attributes),
- **writing** a nested attribute when both types are schema-level SQL `OBJECT`s
  (`CREATE TYPE zzprobe_outer AS OBJECT (id NUMBER, inner zzprobe_inner)`),
- and the existing godror helper `godror.SetAttribute(ctx, ex, obj, name, data)`
  for the same PL/SQL-record case — but see the connection caveat below: it is
  only safe when `ex` is the connection that owns `obj`.

So the failure is specific to setting an attribute whose type is a
package-level PL/SQL `RECORD`; it is the ODPI-C issue referenced by godror's own
workaround (`obj.go`, 1566):

```go
// SetAttribute sets an object's attribute, evading ORA-21602
// https://github.com/oracle/odpi/issues/186
func SetAttribute(ctx context.Context, ex Execer, obj *Object, name string, data *Data) error {
    ...
    if errors.As(err, &ec) && ec.Code() == 21602 {
        val = data.GetObject()
        qry = `DECLARE
  v_obj %s := :1;
BEGIN
  v_obj.%s := :2;
  :3 := v_obj;
END;`
    ...
    obj.ExecContext(ctx, qry, obj, val, sql.Out{Dest: obj})
}
```

**Direct approach (used by OraCall; no Execer, no extra round trip).** Do not set
the record-valued attribute at all: bind its pieces and let PL/SQL assemble the
value in the *same* statement the application already executes:

```sql
DECLARE
  v ORACALL_NEST.OUTER_R;
BEGIN
  v.id    := :1;   -- scalar
  v.inner := :2;   -- INNER_R object (writable on its own)
  v.nums  := :3;   -- NUM_TT collection object
  v.recs  := :4;   -- REC_TAB collection object
  ORACALL_NEST.P_OUTER_R(v, :5);   -- :5 = sql.Out{Dest: ...}
END;
```

This was verified live on one connection, on a single-level collection and on a
table of records included as attributes. Records nested deeper are expanded
recursively (`v.o.inner := :3`, ...); a record whose own attributes are all
scalar/collection is bound as a single object, because its `WriteObject` works.
`lib/objects` generates the plan as

```go
(*T).OraBinds(prefix string, args []any) (stmts []string, binds []any)
```

and `TestNestedBindE2E/TestDirectBind/{record_nested_assembled,deep_record_assembled}`
runs it against the live fixture.

**Consequence for godror.** The existing `godror.SetAttribute(ctx, ex, obj, name,
data)` workaround does work, but only when `ex` is the connection that owns
`obj` (see [Connection affinity](#2a-connection-affinity-of-objects)). A plain
`*sql.DB` may hand out another pooled connection, so threading an `Execer`
through a `context` is not a safe general fix. Solving this inside godror would
need the *object's own* connection in the writer interface, not one supplied by
the caller; until then the direct assembly above is preferable.

**Workaround in OraCall.** Generated `OraBinds` (direct assembly, no Execer).
`TestNestedBindE2E/TestDirectBind/record_nested` still skips *single-object*
binding of `OUTER_R` (ORA-21602); `record_nested_assembled`,
`deep_record_assembled` and `record_nested_read` cover IN via assembly and the
read side.

## 2a. Connection affinity of objects

Objects and `ObjectType`s are created from DPI handles owned by one connection.
There is no API that takes a connection for `Object.SetAttribute`,
`GetAttribute`, `ObjectCollection.Append*` or `First/Next`: those calls operate
through the originating connection's handles. Therefore:

- Use one connection for the whole object lifetime: `db.Conn(ctx)` (or the
  `*sql.Conn`/`*sql.Tx` already in use) for `GetObjectType`, `NewObject`, the
  attribute/collection operations and the statement. Do not rely on `*sql.DB`
  handing the same physical connection back between calls.
- Keep that connection open while any object created from it is alive; the
  handles are invalidated when the connection closes.
- Binding an object created on connection A to a statement on connection B
  happened to work in a probe for a simple collection, but that is not a
  contract — the type and object handles belong to A. Treat objects as
  connection-scoped.
- This is exactly why `godror.SetAttribute(ctx, db, obj, ...)` is unsafe unless
  `db` is guaranteed to resolve to the owning connection, and why the direct
  `OraBinds` assembly (which never needs a second statement) is the safer
  pattern.

The new `dependsOnObj` handling in `Object.Close` makes derived objects safe to
close, but it does not change ownership: closing the parent still invalidates
its elements/attributes.

## 3. Pointer arguments are dereferenced before interface dispatch

`statement.bindVarTypeSwitch` (`stmt.go`, 1312) dereferences any pointer
argument except a short allowlist, *before* the type switch that recognises
`ObjectWriter`, `ObjectScanner` and `driver.Valuer`:

```go
switch value.(type) {
case *driver.Rows, *Object, *timestamppb.Timestamp, *Vector, []*Vector:
default:
    if rv := reflect.ValueOf(value); rv.Kind() == reflect.Pointer {
        ...
        value = rv.Elem().Interface()   // *T becomes T here
    }
}
```

Consequences:

- A type whose `ObjectTypeName`/`WriteObject` are declared on `*T` no longer
  matches `ObjectWriter` after the dereference; the bind fails with
  `1. arg: bindVarTypeSwitch(*T): unknown type` (the error prints the
  dereferenced value). Re-verified with a pointer-receiver `ObjectWriter` on the
  pinned version: `bindVarTypeSwitch(main.ptrRecord): unknown type`.
- To bind directly, generated types must implement `ObjectTypeName` and
  `WriteObject` on the **value** receiver, while `Scan` stays on the pointer
  (`ObjectScanner` is satisfied by `*T`). godror's own test types follow this
  split (`z_plsql_types_test.go`, `MyRecord`), but it is not documented. The
  same split applies to `driver.Valuer`.
- The dereference also applies to `*ObjectCollection`, which has no type
  information of its own; see the crash under gap 4.

**Suggested fix.** Check `driver.Valuer`, `ObjectWriter` and `ObjectScanner`
before dereferencing (or add them to the allowlist), so `*T` and `T` behave the
same. At minimum, document the receiver requirement on `ObjectWriter`.

**Workaround in OraCall.** `lib/objects` emits
`func (x T) ObjectTypeName() string`, `func (x T) WriteObject(*godror.Object) error`
and `func (x *T) Scan(any) error`; the E2E pins the interface set with
compile-time assertions.

**Side effect of the workaround.** Because `T` here is a `protoc-gen-go`
message, the value receivers make `go vet` report `copylocks` for every
generated converter ("passes lock by value: … contains protoimpl.MessageState
contains sync.Mutex"). The code works, and the copy is short-lived, but
vet-clean generated code is only possible once the driver checks the interfaces
before dereferencing (pointer receivers then work too). Reproduced with the
generated `funcs_ora.go` against both the pinned version and
v0.51.6-0.20261108103743-d5815217c841; also recorded in [PLAN.md](PLAN.md) as a
generated-code limitation.

## 4. Untyped OUT destinations fail or crash

Two variants, both hit when a caller mirrors the `ObjectWriter` IN path with a
symmetric, untyped OUT path.

**`*godror.Object` → `DPI-1021`.** Binding a bare `new(godror.Object)` gives

    newVar(typ=0, natTyp=0, sliceLen=1, bufSize=0):
      ORA-00000: DPI-1021: Oracle type 0 is invalid

because the destination carries no type information. Re-verified on the pinned
version.

**`*godror.ObjectCollection` → panic.** A zero-value `*ObjectCollection` is
dereferenced (gap 3) to an `ObjectCollection` whose embedded `*Object` is nil,
and `bindVarTypeSwitch`'s `case ObjectCollection` (`stmt.go`, 1595) then reads
`v.ObjectType.dpiObjectType` at 1596:

```go
var out godror.ObjectCollection
_, err := db.ExecContext(ctx, "BEGIN ORACALL_NEST.P_NUM_TT(:1, :2); END;",
    in, sql.Out{Dest: &out})
// panic: runtime error: invalid memory address or nil pointer dereference
//   godror.(*statement).bindVarTypeSwitch(...) stmt.go:1596
```

**Suggested fix.** For `*Object`/`*ObjectCollection` destinations, resolve the
oracle type from the statement's metadata, or return an explanatory error such as
"create it with ObjectType.NewObject or use an ObjectScanner"; at minimum handle
a nil `ObjectType` in `case ObjectCollection` instead of dereferencing it.

**Workaround in OraCall.** OUT values implement `ObjectScanner`
(`Scan(any)` + `ObjectTypeName`), which works for records, single-level
collections and table-of-record. A pre-typed object also works:
`ot.NewObject()` for `*godror.Object`, or
`godror.ObjectCollection{Object: outObj}` for a collection (this is the path
used by the sparse-key test in gap 5).

## 5. Index-preserving API for associative arrays (fixed)

The previous revision reported that `ObjectCollection` could only append
sequentially, losing `INDEX BY PLS_INTEGER` keys. The pinned version fixes this:

- `SetItem(i int, data *Data)` (`obj.go`, 985) sets the element at an arbitrary
  index; on an empty associative array it creates that index.
- `Indexes() iter.Seq2[int, error]` (`obj.go`, 1621) yields every existing index
  from `First` through `Next` (an empty collection yields nothing).
- `Items() iter.Seq2[*Data, error]` (`obj.go`, 1606) yields the values in index
  order, reusing one scratch `*Data`.

Verified live on `ORACALL_NEST.NUM_TT`:

```go
ot, _ := godror.GetObjectType(ctx, conn, "ORACALL_NEST.NUM_TT")
coll, _ := ot.NewCollection()
defer coll.Close()
var d godror.Data
d.Set(int64(55)); coll.SetItem(5, &d)
d.Set(int64(99)); coll.SetItem(9, &d)
// Indexes: [5 9]

outObj, _ := ot.NewObject()
out := godror.ObjectCollection{Object: outObj}
_, err := conn.ExecContext(ctx, "BEGIN ORACALL_NEST.P_NUM_TT(:1, :2); END;",
    coll, sql.Out{Dest: &out})
// err == nil; out.Indexes() = [5 9]; out.Get(5) = 55, out.Get(9) = 99
```

After `AppendData` three times and `Delete(1)` the indexes are `[0 2]`, so the
sparse case is stable in both directions. A zero-value `*ObjectCollection` OUT
still panics (gap 4); pre-type it as shown.

**Remaining limitation in OraCall.** The driver API is now key-aware, but the
generated types still expose collections as Go slices, which cannot carry keys,
and the legacy `SliceWriteObject` path appends. Key-preserving write is
therefore possible (via a future keyed API in `lib/objects`, using `SetItem` and
`Indexes`) but is not implemented; PLAN.md §2.3a records that decision.

## Verified-working godror behaviour (for contrast)

All of the following were exercised live by `TestNestedBindE2E`, the probes
behind this note, and `TestObjectCollectionSparseKeys`:

- `godror.GetObjectType(ctx, db, "OWNER.PACKAGE.TYPE")` for package-level
  `RECORD` and collection types, with `ObjectType.FullName()` including the
  package (`DEMO.ORACALL_NEST.NUM_TT`).
- Direct IN binding through `ObjectWriter`, and direct OUT binding through
  `sql.Out{Dest: &v}` with `ObjectScanner`: table of scalar (including empty),
  table of record (including `DATE` → `*timestamppb.Timestamp`), record of
  scalars.
- Building a record that contains another record **in the call statement**:
  `DECLARE v OUTER_R; BEGIN v.inner := :1; v.nums := :2; ...; pkg.p(v, :n); END;`
  with the leaf record and the collections bound as objects (direct approach,
  no Execer; `OraBinds` in OraCall). Two nesting levels work too
  (`v.o.inner := :k`).
- Client-side `WriteObject`/`Scan` of a table-of-table (`[[11,22],[33]]`) and of
  a table of records, with `CollectionOf.NewObject()` + `AppendObject` and
  `First`/`Next`/`GetItem`.
- Setting scalar- and collection-valued attributes of a package-level PL/SQL
  record via `attr.ObjectType.NewCollection()` + `data.SetObject(coll.Object)`.
- Reading nested records/collections produced by the server (anonymous PL/SQL
  `:1 := r`).
- Sparse associative-array keys through `SetItem` + `Indexes`, including an
  IN/OUT round trip with a pre-typed `ObjectCollection` (gap 5).
- `godror.SetAttribute(ctx, ex, obj, name, data)` as the ORA-21602 workaround
  (requires an `Execer`; see gap 2).

## Appendix: fixture

```sql
CREATE OR REPLACE PACKAGE ORACALL_NEST AS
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
```

The full body (each procedure assigns its IN parameter to its OUT parameter)
lives in `lib/objects/nested_object_test.go` (`nestedPackageDDL`).

Schema-level nested-object probe used for gap 2:

```sql
CREATE OR REPLACE TYPE ZZPROBE_INNER AS OBJECT (num NUMBER, txt VARCHAR2(10));
CREATE OR REPLACE TYPE ZZPROBE_OUTER AS OBJECT (id NUMBER, inner ZZPROBE_INNER);
```
