---
title: Upgrade and rollback
---

## Local release assets

### Before you start: Qdrant version

Compare the Qdrant version in your current Compose file with the new one. Releases that pinned digest `f1c7272c…` run 1.17.0; newer ones pin 1.20.0. If the version does not change, continue with [Replace the Compose file](#replace-the-compose-file).

If it changes, do this first, while the old version is still running:

1. Stop `memory-mcp`, create a snapshot of every collection, and copy the snapshots out of the container. They are the only way back to the old version.
2. Keep the unmodified Compose file: `cp compose.yaml compose.previous.yaml`.
3. Upgrade one minor version at a time, as Qdrant recommends: run `memory-qdrant` on `qdrant/qdrant:v1.18.3`, then `v1.19.2`. Wait until every collection is `green` before each next step.
4. Continue below with the new Compose file, which starts 1.20.0. Skip its first `cp` command, because `compose.previous.yaml` already holds the original file.

### Replace the Compose file

Keep the current file as a rollback candidate, download the architecture-specific asset for the desired version, and verify its checksum before replacing `compose.yaml`:

```bash
cp compose.yaml compose.previous.yaml
curl -fsSLo compose.next.yaml https://github.com/Dzarlax-AI/personal_memory/releases/download/vX.Y.Z/compose.local-arm64.yaml
curl -fsSLo SHA256SUMS.next https://github.com/Dzarlax-AI/personal_memory/releases/download/vX.Y.Z/SHA256SUMS
grep 'compose.local-arm64.yaml' SHA256SUMS.next | sed 's/compose.local-arm64.yaml/compose.next.yaml/' | shasum -a 256 -c -
mv compose.next.yaml compose.yaml
docker compose pull
docker compose up -d memory-qdrant memory-embeddings
```

If you changed `VERIFY_AFTER_DAYS`, `VERIFY_PERMANENT_AFTER_DAYS`, or `TEMPORARY_FACT_DAYS`, copy your values from `compose.previous.yaml` into `compose.yaml` before starting `memory-mcp`.

Use `amd64` instead of `arm64` on Intel/AMD. Observe TEI as described in [Installation](../../getting-started/installation/), then start the application:

```bash
docker compose up -d --wait --wait-timeout 120 memory-mcp
curl -fsS http://127.0.0.1:8000/health
```

### Roll back

Use these commands only if both Compose files pin the same Qdrant version. Restore `compose.previous.yaml`, pull its pinned images, and repeat the same staged start. Named volumes remain in place.

```bash
mv compose.previous.yaml compose.yaml
docker compose pull
docker compose up -d memory-qdrant memory-embeddings
docker compose up -d --wait --wait-timeout 120 memory-mcp
```

If the Qdrant version changed, do not run the commands above and do not start the old version on the upgraded volume. Start it with a new, empty volume and restore the snapshots from the preparation step. To roll back only the application, keep the new Qdrant image and change just the `memory-mcp` image.

Stop if a release declares a data migration or embedding identity changes. Such a release needs a separate migration and rollback contract; deleting volumes is not rollback.

## Production deployment

Preflight reviewed configuration and compatibility, then take and identify a Qdrant snapshot. The checked-in Compose file uses `:latest`; before pulling or starting anything, create a reviewed local override that selects an immutable application image. Keep the previous immutable reference for rollback.

```bash
# Replace the example tag with the reviewed published sha-* tag.
cat > compose.release.yml <<'EOF'
services:
  memory-mcp:
    image: ghcr.io/dzarlax-ai/personal-memory:sha-0123456789abcdef
EOF
docker compose -f docker-compose.yml -f compose.release.yml config
docker compose -f docker-compose.yml -f compose.release.yml pull
docker compose -f docker-compose.yml -f compose.release.yml up -d
docker compose -f docker-compose.yml -f compose.release.yml ps
curl -fsS https://mcp.example.com/health
```

Health alone is insufficient: connect an authenticated client to `/memory` and exercise its expected path. If it fails, inspect logs and change the override to the previous immutable image; run `pull` and `up -d` with both files again, then recheck health plus the client path.

Stop if embedding identity rejects a model or collection mismatch, snapshots are unavailable, or the release includes a lifecycle/data operation. Those require a separate recovery decision.

## Changing embedding backends

An application upgrade alone does not change the selected embedding profile.
`EMBED_PROFILES_FILE` can select local TEI/llama.cpp or cloud OpenAI/Google
backends independently for facts and documents. Keep the server and standalone
indexer on the same reviewed binding file.

Changing provider, model, input profile, dimensions, or normalization creates a
different vector space. Prepare and verify new collections before switching
bindings; preserve old collections and the prior configuration. After writes to
the new space, selecting the old collections would lose those changes. Use the
[manifest-bound migration and reverse-migration procedure](https://github.com/Dzarlax-AI/personal_memory/blob/main/docs/examples/embedding-backends/README.md)
with stopped writers, or rebuild document collections from their authoritative
source directory, as specified by that guide.
