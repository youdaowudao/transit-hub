#!/usr/bin/env bash
set -Eeuo pipefail
chanshui_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$chanshui_root"
go -C chanshui test -p=1 ./... -count=1
go -C backend test -p=1 ./internal/modules/chanshui ./internal/config ./internal/modules/system -count=1
go -C backend test -p=1 ./internal/modules/connection_health -run 'Test.*Audit' -count=1
npm --prefix frontend run test -- chanshui
npm --prefix chanshui/web test
