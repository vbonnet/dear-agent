#!/usr/bin/env bash
#
# install-deepsec-hook.sh — install a git pre-push hook that runs an
# incremental deepsec scan on the files changed in the push.
#
# Design notes:
#  - Soft-fail by default. Findings print a warning; the push proceeds.
#    CI is the hard gate. Run with --strict to make the hook exit non-zero
#    on findings (you can still bypass with `git push --no-verify`, but
#    then you've consciously chosen to).
#  - Idempotent. Re-running rewrites the deepsec block between sentinel
#    markers. Other content in the hook is left alone, so this coexists
#    with `make install-hooks` (the act-validator pre-push hook), as long
#    as that one is installed first: it overwrites the whole file.
#  - Uninstall with --uninstall (removes only the deepsec block).
#
# Usage:
#   scripts/install-deepsec-hook.sh             # install (soft-fail)
#   scripts/install-deepsec-hook.sh --strict    # install (block on findings)
#   scripts/install-deepsec-hook.sh --uninstall # remove

set -euo pipefail

MODE="soft"
ACTION="install"

while [ $# -gt 0 ]; do
  case "$1" in
    --strict)    MODE="strict"; shift ;;
    --soft)      MODE="soft"; shift ;;
    --uninstall) ACTION="uninstall"; shift ;;
    -h|--help)   sed -n '3,20p' "$0"; exit 0 ;;
    *)           echo "unknown arg: $1" >&2; exit 2 ;;
  esac
done

REPO_ROOT="$(git rev-parse --show-toplevel)"
HOOKS_DIR="$(git rev-parse --git-dir)/hooks"
HOOK="$HOOKS_DIR/pre-push"
BEGIN="# >>> deepsec-incremental BEGIN (managed by scripts/install-deepsec-hook.sh)"
END="# <<< deepsec-incremental END"

mkdir -p "$HOOKS_DIR"

# The new hook is built next to the old one and then renamed over it, so a
# failure halfway leaves the old hook working. Renaming also replaces a hook
# that is a symlink instead of writing through it into a file others may share.
rest="$(mktemp "$HOOKS_DIR/.deepsec-rest.XXXXXX")"
new="$(mktemp "$HOOKS_DIR/.deepsec-new.XXXXXX")"
trap 'rm -f "$rest" "$new"' EXIT

# Everything in the hook but our block (idempotency + uninstall share this path).
if [ -f "$HOOK" ]; then
  awk -v b="$BEGIN" -v e="$END" '
    $0 == b { skip = 1; next }
    $0 == e { skip = 0; next }
    !skip   { print }
  ' "$HOOK" > "$rest"
fi

if [ "$ACTION" = "uninstall" ]; then
  if ! grep -qxF "$BEGIN" "$HOOK" 2>/dev/null; then
    echo "No deepsec block in $HOOK"
    exit 0
  fi
  # If the file is now empty (just shebang / `set` / comments / blanks),
  # drop it so nothing fires on push. If the user added other content,
  # leave the file alone — we only own the marked block.
  residue="$(grep -vE '^(#|set |\s*$)' "$rest" || true)"
  if [ -z "$residue" ]; then
    rm -f "$HOOK"
    echo "Removed empty $HOOK"
  else
    # mktemp makes private files, and git skips a hook that is not executable.
    if [ -x "$HOOK" ]; then chmod 755 "$rest"; else chmod 644 "$rest"; fi
    mv -f "$rest" "$HOOK"
    echo "Removed deepsec block from $HOOK (other hook content preserved)"
  fi
  exit 0
fi

soft_flag=""
[ "$MODE" = "soft" ] && soft_flag=" --soft"

# The block goes first, right after the shebang: `make install-hooks` writes a
# hook that ends in `exec`, and nothing after that line would ever run. The
# hook receives stdin from git (lines of `local-ref local-sha remote-ref
# remote-sha`). We don't need it, because we just diff vs the remote-tracking
# branch, so the scan gets none and the rest of the hook still finds it.
first=""
IFS= read -r first < "$rest" || true
skip_lines=0
{
  if [ ! -s "$rest" ]; then
    printf '#!/usr/bin/env bash\nset -e\n'
  elif [ "${first#\#!}" != "$first" ]; then
    printf '%s\n' "$first"
    skip_lines=1
  fi
  cat <<HOOK_BLOCK
$BEGIN
# Runs deepsec on files changed vs origin/main.
if [ -x "$REPO_ROOT/scripts/deepsec-incremental.sh" ]; then
  if [ -n "\${DEEPSEC_SKIP:-}" ]; then
    echo "[pre-push] DEEPSEC_SKIP set — skipping deepsec scan" >&2
  else
    "$REPO_ROOT/scripts/deepsec-incremental.sh" --since origin/main$soft_flag </dev/null || rc=\$?
    if [ "\${rc:-0}" -ne 0 ]; then exit "\$rc"; fi
  fi
fi
$END
HOOK_BLOCK
  tail -n "+$((skip_lines + 1))" "$rest"
} > "$new"
chmod 755 "$new"
mv -f "$new" "$HOOK"

echo "Installed deepsec pre-push hook ($MODE mode) at $HOOK"
echo "Bypass for a single push: DEEPSEC_SKIP=1 git push"
echo "Uninstall: scripts/install-deepsec-hook.sh --uninstall"
