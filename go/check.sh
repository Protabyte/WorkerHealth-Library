#!/bin/sh
# Checks the Go code offline. Set GO to the go command if it is not on the PATH.
set -eu
cd "$(dirname "$0")"
GO=${GO:-go}
export GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-mod=readonly
unformatted=$("$("$GO" env GOROOT)/bin/gofmt" -l .)
[ -z "$unformatted" ] || { echo "not formatted: $unformatted"; exit 1; }
"$GO" vet ./...
"$GO" test -count=1 ./...
"$GO" test -count=1 -race ./...
