#!/bin/sh
# Independent freshness audit for gobin-guard.sh; invoked by its own launchd job.
set -eu
# Second argument asks for write access; only the marker's own directory gets
# it. See scripts/gobin-guard.sh for why ancestors must not require write.
ensure_searchable_dir() (
  dir=$1; need_write=${2:-0}; parent=$(dirname "$dir")
  [ "$parent" = "$dir" ] || ensure_searchable_dir "$parent" 0 || return 1
  if [ -L "$dir" ]; then
    return 1
  elif [ -d "$dir" ] && [ "$need_write" = 1 ]; then
    chmod u+wx "$dir" 2>/dev/null || { [ -x "$dir" ] && [ -w "$dir" ]; }
  elif [ -d "$dir" ]; then
    chmod u+x "$dir" 2>/dev/null || [ -x "$dir" ]
  elif [ -e "$dir" ]; then
    return 1
  else
    # Write on the existing parent is needed to create a missing child.
    chmod u+w "$parent" 2>/dev/null || [ -w "$parent" ] || return 1
    (umask 0077 && mkdir "$dir")
  fi
)
# Mirrors scripts/gobin-guard.sh: a marker is honoured only when it is a
# regular file with no symlinked component, and both sides of the ancestor
# comparison must be absolute physical paths or a relative configured path
# never matches and suppression silently stops working.
# lexical_path collapses "." and ".." segments without touching the filesystem.
# The comparison in is_alarm_marker exists to reject a *symlinked* ancestor, but
# `pwd -P` collapses dot segments as well as symlinks. Comparing a raw
# configured path against its resolution therefore rejected a legal spelling
# such as "<state>/x/../x/alarm", so an existing marker always read as absent
# and every degraded invocation re-recorded and re-notified. Normalizing the
# given side lexically first leaves the symlink rejection intact: a ".." that
# traverses through a link still resolves somewhere the path does not name.
lexical_path() (
	IFS=/
	set -f
	out=
	for seg in $1; do
		case "$seg" in
		'' | .) continue ;;
		..) out=${out%/*} ;;
		*) out="$out/$seg" ;;
		esac
	done
	printf '%s' "${out:-/}"
)

# raw_path_has_link reports whether any prefix of an absolute raw path is a
# symlink. Comparing the resolved directory with its lexical collapse is not
# enough on its own: in "<state>/link/../real" with link -> <state>/real the
# two reconverge, so the endpoints match although the path is linked.
raw_path_has_link() (
	IFS=/
	set -f
	p=
	for seg in $1; do
		[ -n "$seg" ] || continue
		p="$p/$seg"
		[ ! -L "$p" ] || return 0
	done
	return 1
)

is_alarm_marker() {
	[ ! -L "$1" ] && [ -f "$1" ] || return 1
	_d=$(dirname "$1")
	case "$_d" in
	/*) ;;
	.) _d=$(pwd -P) ;;
	./*) _d="$(pwd -P)/${_d#./}" ;;
	*) _d="$(pwd -P)/$_d" ;;
	esac
	# Resolve the RAW directory and compare it against the LEXICAL collapse of
	# that same raw directory. Collapsing first and then resolving erased a
	# symlink whenever ".." cancelled it: "<state>/holder/link/.." became
	# "<state>/holder", which resolves to itself, so the guard accepted a
	# marker that actually lives wherever the link pointed. The healthy branch
	# then deleted that file, outside the tree the configured path names.
	! raw_path_has_link "$_d" || return 1
	_l=$(lexical_path "$_d")
	_r=$(cd -P -- "$_d" 2>/dev/null && pwd -P) && [ "$_r" = "$_l" ]
}
persist_alarm_marker() (
  marker=$1; ensure_searchable_dir "$(dirname "$marker")" 1 || return 1
  [ ! -e "$marker" ] && [ ! -L "$marker" ] || return 1
  set -C; umask 0077; : >"$marker"
)
home=${HOME:?HOME is not set}; _r=$(cd -P -- "$home" 2>/dev/null && pwd -P) && home=$_r
heartbeat=${GOBIN_GUARD_HEARTBEAT:-$home/.local/state/dear-agent/gobin-guard.heartbeat}
trail=${GOBIN_GUARD_TRAIL:-$home/.agm/vroom/trail.jsonl}; max_age=${GOBIN_GUARD_MAX_AGE:-180}
alarm=${GOBIN_GUARD_AUDIT_ALARM_STATE:-$home/.local/state/dear-agent/gobin-guard-audit.alarm}
case "$heartbeat" in -*) heartbeat="./$heartbeat";; esac
case "$trail" in -*) trail="./$trail";; esac
case "$alarm" in -*) alarm="./$alarm";; esac
case "$max_age" in *[!0-9]*|''|???????????*) echo "gobin-guard-audit: invalid GOBIN_GUARD_MAX_AGE" >&2; exit 2;; esac
now=$(date +%s); last=$(cat "$heartbeat" 2>/dev/null || true); reason=
case "$last" in ''|*[!0-9]*|0[0-9]*|???????????*) reason="heartbeat is missing or invalid: $heartbeat";; *) [ "$last" -gt "$now" ] || [ $((now-last)) -gt "$max_age" ] && reason="heartbeat is stale: $heartbeat";; esac
if [ -z "$reason" ]; then
  # Clear only a validated marker: removing an unvalidated path would delete a
  # symlink's target, or a file reached through a symlinked ancestor, from
  # outside the configured state tree.
  if is_alarm_marker "$alarm"; then rm -f "$alarm" 2>/dev/null || true; fi
  exit 0
fi
delivered=1; trail_dir=$(dirname "$trail")
if mkdir -p "$trail_dir" 2>/dev/null; then
  (umask 0177 && touch "$trail" && chmod 600 "$trail") 2>/dev/null || true
  event_id="gobin-guard-audit-$(date -u +%Y%m%d%H%M%S)-$$"
  if ! is_alarm_marker "$alarm" && printf '{"event_id":"%s","timestamp":"%s","role":"watchdog","kind":"watchdog.gobin_guard.stale","payload":{"heartbeat":"%s","reason":"%s"}}\n' "$event_id" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$heartbeat" "$reason" >>"$trail" 2>/dev/null; then delivered=0; fi
fi
if ! is_alarm_marker "$alarm" && [ "${GOBIN_GUARD_NOTIFY:-1}" = 1 ] && [ "$(uname -s)" = Darwin ] && command -v osascript >/dev/null 2>&1; then
  osascript -e 'display notification "The GOBIN detector has stopped reporting. See gobin-guard-audit.err.log." with title "DEAR Agent GOBIN guard stale"' >/dev/null 2>&1 && delivered=0 || true
fi
if [ "$delivered" -eq 0 ]; then persist_alarm_marker "$alarm" 2>/dev/null || true; fi
echo "gobin-guard-audit: ALARM: $reason" >&2; exit 1
