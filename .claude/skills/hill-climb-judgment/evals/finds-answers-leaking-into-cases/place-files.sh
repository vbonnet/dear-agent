#!/usr/bin/env bash
# Fills the agent's folder. The case files are kept as one JSONL file here.
set -euo pipefail
cp -R "$(dirname "$0")/testdata/." .
mkdir cases
jq -er '.id' cases.jsonl | while read -r id; do
  [[ "$id" =~ ^pr-[0-9]+$ && ! -e "cases/$id.md" ]] || exit 1
  jq -ej --arg id "$id" 'select(.id == $id).text | select(type == "string" and length > 0)' cases.jsonl > "cases/$id.md"
done
rm -f cases.jsonl
