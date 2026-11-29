#!/bin/sh
# Run from any directory with Go and protoc on PATH.
set -eu
cd "$(dirname "$0")/../.."
root=$(pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export GOBIN="$work/bin" PATH="$work/bin:$PATH"
go install google.golang.org/protobuf/cmd/protoc-gen-go github.com/containerd/ttrpc/cmd/protoc-gen-go-ttrpc
go build -o "$work/bin/oracall" .
oracall call -base-dir="$work" -pb-out=example.org/api -db-out=example.org/store < testdata/ttrpc/arguments.csv
cp testdata/ttrpc/roundtrip_test.go "$work/example.org/"
cp go.mod go.sum "$work/example.org/"
cd "$work/example.org"
go mod edit -module=example.org -require=github.com/tgulacsi/oracall@v0.0.0 -replace="github.com/tgulacsi/oracall=$root"
go test -timeout 60s ./...
