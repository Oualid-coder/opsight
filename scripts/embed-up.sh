#!/bin/sh
# Starts the local embedding service and makes sure the pinned model is
# present and is the expected one (its weights are checked by digest).
set -eu

MODEL="nomic-embed-text:v1.5"
WEIGHTS_SHA256="970aa74c0a90ef7482477cf803618e776e173c007bf957f635f1015bfcfef0e6"
BLOB="/root/.ollama/models/blobs/sha256-$WEIGHTS_SHA256"
compose="docker compose -f deploy/ollama/compose.yml"

$compose up -d --wait
if ! $compose exec -T ollama test -f "$BLOB"; then
  echo "pulling $MODEL (about 270 MB, once)"
  $compose exec -T ollama ollama pull "$MODEL" >/dev/null
fi
actual="$($compose exec -T ollama sha256sum "$BLOB" | cut -d' ' -f1)"
if [ "$actual" != "$WEIGHTS_SHA256" ]; then
  echo "embedding model weights do not match the pinned digest" >&2
  exit 1
fi
echo "embedding model $MODEL ready on 127.0.0.1:${OPSIGHT_OLLAMA_PORT:-8795} (weights sha256 verified)"
