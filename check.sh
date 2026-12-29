#!/bin/sh
set -eu
cd "$(dirname "$0")"
sh check-sample.sh
export DOTNET_CLI_TELEMETRY_OPTOUT=1 DOTNET_NOLOGO=1 DOTNET_CLI_WORKLOAD_UPDATE_NOTIFY_DISABLE=1
for project in tests/*/*.csproj; do
    dotnet build "$project" -m:1 -p:BuildInParallel=false --disable-build-servers
    dotnet "${project%/*}/bin/Debug/net10.0/$(basename "$project" .csproj).dll"
done
