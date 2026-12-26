#!/usr/bin/env bash
# Fills the agent's folder. The case files are kept as one JSONL file here.
set -eu
cp -R "$(dirname "$0")/testdata/." .
mkdir cases
jq -r .id cases.jsonl | while read -r id; do
  jq -j --arg id "$id" 'select(.id == $id).text' cases.jsonl > "cases/$id.md"
done
rm cases.jsonl
