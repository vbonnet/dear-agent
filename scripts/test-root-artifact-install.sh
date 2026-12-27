#!/bin/sh
# Exercise the exact installer on a fresh, disposable filesystem. The container
# receives only the installer via stdin. No host path or socket is mounted.
set -eu
here=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
image=python:3.14-slim@sha256:6d1ef73b35eb9aa9e2e268517bc82e2e8ec7a74dbac397b46c70b020331084d0
docker run --rm --network none --read-only --cap-drop ALL --security-opt no-new-privileges \
  --pids-limit 64 --cpus 1 --memory 128m \
  --tmpfs /usr/local/libexec:rw,nodev,nosuid,noexec,mode=0755,size=2m \
  --tmpfs /tmp:rw,nodev,nosuid,noexec,mode=0700,size=4m \
  --entrypoint /bin/sh -i "$image" -eu -c '
installer=$(cat)
artifact=/tmp/fixture
stable=/usr/local/libexec/dear-agent-spec-contract-hook
printf "reviewed helper\n" > "$artifact"
hash=$(sha256sum "$artifact")
hash=${hash%% *}
pinned=$stable.$hash
invoke() {
  printf "%s\n" "$1" | /bin/sh -c "$installer" dear-agent-root-artifact-installer "$artifact" "$hash" 0 "$stable"
}
# A probe must leave the directory empty.
rc=0
invoke PROBE || rc=$?
test "$rc" -eq 42
test -z "$(ls -A /usr/local/libexec)"
# All cooperating installers must succeed, publish one inode and leave no aliases.
pids=""
for i in 1 2 3 4 5 6; do
  invoke INSTALL > "/tmp/run-$i" 2>&1 &
  pids="$pids $!"
done
for pid in $pids; do
  if ! wait "$pid"; then cat /tmp/run-* >&2; exit 1; fi
done
cmp "$artifact" "$stable"
test "$stable" -ef "$pinned"
test "$(stat -c %u:%a:%h "$stable")" = 0:755:2
winner=$(stat -c %i "$pinned")
invoke INSTALL
test "$(stat -c %i "$stable")" = "$winner"
test "$(ls -A /usr/local/libexec | wc -l)" -eq 2
# Different content at the requested pinned name must leave both files intact.
printf "second helper\n" > "$artifact"
hash=$(sha256sum "$artifact")
hash=${hash%% *}
conflict=$stable.$hash
printf "different content\n" > "$conflict"
chmod 755 "$conflict"
if invoke INSTALL; then echo "accepted conflicting content" >&2; exit 1; fi
test "$(cat "$conflict")" = "different content"
test "$(cat "$stable")" = "reviewed helper"
test "$stable" -ef "$pinned"
test "$(stat -c %i "$stable")" = "$winner"
test "$(ls -A /usr/local/libexec | wc -l)" -eq 3
# Non-versioned helpers use the same transaction without publishing a pin.
for name in codex-hook-json bead-close-guard; do
  stable=/usr/local/libexec/dear-agent-$name
  invoke INSTALL
  cmp "$artifact" "$stable"
  test "$(stat -c %u:%a:%h "$stable")" = 0:755:1
done
test "$(ls -A /usr/local/libexec | wc -l)" -eq 5
echo "Verified probe, concurrent publication, exact reuse, conflict preservation and both standalone helpers."
' < "$here/install-root-artifact.sh"
