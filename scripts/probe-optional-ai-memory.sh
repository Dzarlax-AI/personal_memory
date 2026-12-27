#!/bin/sh
# Isolated storage/protocol acceptance; embeddings are synthetic, no model keys.
set -eu
cd "$(dirname "$0")/.."
scratch=$(mktemp -d "${TMPDIR:-/tmp}/memory-release-probe.XXXXXX")
name="personal-memory-release-probe-$$"
started=false
cleanup() {
  if [ "$started" = true ]; then docker stop "$name" >/dev/null 2>&1 || true; fi
  rm -rf "$scratch"
}
trap cleanup EXIT HUP INT TERM
# Existing pinned Qdrant image only; this command performs no image download.
image=sha256:9bfc89f9914fc14876a88c05270685921a55b8877b254a98bcc1cc2f0a424cd2
docker image inspect "$image" >/dev/null
mkdir -p eval-results/optional-ai-memory-v2/release-preparation
go build -o "$scratch/server" ./cmd/server
go build -o "$scratch/client" scripts/probes/optional-ai-memory-client.go
docker run --rm -d --name "$name" -p 127.0.0.1::6333 "$image" >/dev/null
started=true
port=$(docker port "$name" 6333/tcp | sed 's/.*://')
PROBE_SERVER_BINARY="$scratch/server" PROBE_QDRANT_URL="http://127.0.0.1:$port" "$scratch/client"
