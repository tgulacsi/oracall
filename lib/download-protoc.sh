#!/bin/sh
set -u
set -e
set -x
tmpdir="${TMPDIR:-/tmp}/$(basename "$0")-$$"
mkdir -p "$tmpdir"
GOPATH="${GOPATH:-$(go env GOPATH)}"
mkdir -p $GOPATH/src/google/protobuf
dst="$tmpdir/protoc-linux_x86_64.zip"
if ! [ -e "$dst" ]; then
	curl -L -sS "$(curl -L -sS https://github.com/protocolbuffers/protobuf/releases/ \
		| sed -n -e 's/^.* href="\([^"]*linux-x86_64.zip\)".*$/https:\/\/github.com\1/p' \
		| grep -F -v java \
		| sort -ur \
		| head -n 1)" -o "$dst"
fi
cd "$GOPATH" && unzip -o "$dst"
rsync -a include/google/ "$GOPATH/src/google/"
rm -rf include/google
rmdir include || echo ''

rm -rf "$tmpdir"
cd - >/dev/null
go install google.golang.org/protobuf/cmd/protoc-gen-go github.com/containerd/ttrpc/cmd/protoc-gen-go-ttrpc
