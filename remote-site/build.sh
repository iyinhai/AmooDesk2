#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
domain="${RELAY_DOMAIN:-relay.invalid}"
if ! [[ "$domain" =~ ^([a-z0-9][a-z0-9-]*\.)+[a-z][a-z0-9-]+$ ]]; then echo '请指定中转根域名' >&2; exit 1; fi
dest=dist/remote
mkdir -p "$dest"
cp remote-site/{index.html,ui.js,api.js,config.js,style.css} web/mark.png "$dest/"
for file in index.html api.js; do
    sed "s/\.relay\.invalid/.$domain/g" "remote-site/$file" > "$dest/$file"
done
for js in "$dest"/*.js; do node --check "$js";done
