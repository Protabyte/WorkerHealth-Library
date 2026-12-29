#!/bin/sh
set -eu
cd "$(dirname "$0")"
export DOTNET_CLI_TELEMETRY_OPTOUT=1 DOTNET_NOLOGO=1 DOTNET_CLI_WORKLOAD_UPDATE_NOTIFY_DISABLE=1
set -- samples/*/*.csproj
project=$1
dotnet build "$project" -m:1 -p:BuildInParallel=false --disable-build-servers
out=$(mktemp)
trap 'rm -f "$out"' EXIT
dotnet "${project%/*}/bin/Debug/net10.0/$(basename "$project" .csproj).dll" > "$out"
cat "$out"
diff -u "${project%/*}/expected.txt" "$out"
