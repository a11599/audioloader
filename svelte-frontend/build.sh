#!/usr/bin/env bash
# Prepare production web files for Go's embedded filesystem.
set -euo pipefail
cd "$(dirname "$0")"

[ -d node_modules ] || npm ci
BASE_URL=/static/ npm run build

node --input-type=module <<'JS'
import { cpSync, rmSync, writeFileSync } from 'node:fs'

const target = '../server/static'
rmSync(target, { recursive: true, force: true })
cpSync('dist', target, { recursive: true })
// Embedded builds use the same origin for both the UI and API.
writeFileSync(`${target}/app-config.json`, '{\n  "servicesBasePath": ""\n}\n')
JS

echo 'Prepared server/static for embedding; rebuild the Go binary to apply changes.'
