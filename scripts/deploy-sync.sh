#!/usr/bin/env bash
# deploy-sync.sh — ships cmd/sync to the Railway cron service "vetapp-sync"
# (project thorough-art), which runs `./sync --two-way` at 00:00 UTC =
# 04:00 Tbilisi. See SYNC.md → Nightly job.
#
# The service is deliberately NOT connected to GitHub: the repo's
# railway.json belongs to the API, and a change to the sync (which writes
# to the live PHP database) should go live only when someone runs this.
# Build/start/cron settings live on the service itself.
#
# Uploads only go.mod, go.sum and cmd/sync (the tool has no internal deps).
set -euo pipefail
cd "$(dirname "$0")/.."
PROJECT=2e2db2e5-97b5-4fbe-b0e1-ef9071721556

go vet ./cmd/sync
go test ./cmd/sync
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/cmd"
cp go.mod go.sum "$tmp/"
cp -R cmd/sync "$tmp/cmd/"
rm -f "$tmp"/cmd/sync/*_test.go
cd "$tmp"
railway up --project "$PROJECT" --environment production --service vetapp-sync --ci \
  -m "cmd/sync $(git -C "$OLDPWD" rev-parse --short HEAD)"
