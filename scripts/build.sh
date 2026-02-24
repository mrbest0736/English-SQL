#!/usr/bin/env bash
# scripts/build.sh – one-shot build-and-run script for English-SQL.
# Usage: ./scripts/build.sh  [script.txt]
# Defaults to examples/file_ops.txt when no argument is supplied.

set -euo pipefail

SCRIPT="${1:-examples/file_ops.txt}"
DRIVER="./english-sql"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"

cd "$ROOT"

# ── 1. Check prerequisites ────────────────────────────────────────────────
if ! command -v go &>/dev/null; then
    echo "❌  'go' not found. Install Go 1.22+ and retry." >&2
    exit 1
fi
if ! command -v gcc &>/dev/null && ! command -v cc &>/dev/null && ! command -v clang &>/dev/null; then
    echo "❌  No C compiler found (tried gcc, cc, clang). Install one and retry." >&2
    exit 1
fi

# ── 2. Build the Go compiler driver ───────────────────────────────────────
echo "→  Building English-SQL compiler …"
go build -o english-sql ./cmd
echo "   Done: $(du -h english-sql | cut -f1) binary at $ROOT/english-sql"

# ── 3. Run the script ─────────────────────────────────────────────────────
echo "→  Running script: $SCRIPT"
"$DRIVER" "$SCRIPT"

echo ""
echo "✅  Done"
