#!/usr/bin/env bash
set -euo pipefail

SERVER_URL="${SERVER_URL:-}"
TERMINAL_TOKEN="${TERMINAL_TOKEN:-}"
IMAGE_VERSION_ID="${IMAGE_VERSION_ID:-}"
CACHE_DIR="${CACHE_DIR:-/tci/cache}"
OUTPUT_PATH="${OUTPUT_PATH:-}"
SHA256="${SHA256:-}"

if [[ -z "$SERVER_URL" || -z "$TERMINAL_TOKEN" || -z "$IMAGE_VERSION_ID" ]]; then
  echo "SERVER_URL, TERMINAL_TOKEN, and IMAGE_VERSION_ID are required" >&2
  exit 2
fi

mkdir -p "$CACHE_DIR"
if [[ -z "$OUTPUT_PATH" ]]; then
  OUTPUT_PATH="$CACHE_DIR/image-version-$IMAGE_VERSION_ID.qcow2"
fi

PARTIAL_PATH="$OUTPUT_PATH.part"
DOWNLOAD_URL="${SERVER_URL%/}/api/agent/images/$IMAGE_VERSION_ID/download"
existing_size=0
if [[ -f "$PARTIAL_PATH" ]]; then
  existing_size="$(stat -c%s "$PARTIAL_PATH")"
fi

if [[ "$existing_size" -gt 0 ]]; then
  curl -fL \
    -H "Authorization: Bearer $TERMINAL_TOKEN" \
    -H "Range: bytes=$existing_size-" \
    --output - \
    "$DOWNLOAD_URL" >> "$PARTIAL_PATH"
else
  curl -fL \
    -H "Authorization: Bearer $TERMINAL_TOKEN" \
    --output "$PARTIAL_PATH" \
    "$DOWNLOAD_URL"
fi

if [[ -n "$SHA256" ]]; then
  printf '%s  %s\n' "$SHA256" "$PARTIAL_PATH" | sha256sum -c --status -
fi

mv "$PARTIAL_PATH" "$OUTPUT_PATH"
echo "$OUTPUT_PATH"
