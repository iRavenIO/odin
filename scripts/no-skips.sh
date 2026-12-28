#!/usr/bin/env bash
# no-skips.sh COMMAND...: runs go test -v and fails when a test was skipped that scripts/may-skip.txt does not name.
# MAY_SKIP names another list.
set -euo pipefail

list=${MAY_SKIP:-$(dirname "$0")/may-skip.txt}
if [ $# -eq 0 ] || [ ! -r "$list" ]; then
  echo "no-skips: a command and a list that can be read are needed" >&2
  exit 2
fi
log=$(mktemp)
trap 'rm -f "$log"' EXIT

status=0
"$@" 2>&1 | tee "$log" || status=$?
if [ "$status" -ne 0 ]; then
  exit "$status"
fi
# Without -v a skipped test leaves no line at all.
if ! grep -q -e '--- PASS: ' "$log"; then
  echo "no-skips: the log names no test that passed; go test needs -v" >&2
  exit 1
fi
bad=0
while read -r name; do
  # A name on the list needs a reason after it. A subtest is named in full.
  if ! awk -v name="$name" '$1 == name && NF > 1 { found = 1 } END { exit !found }' "$list"; then
    echo "no-skips: $name was skipped, and $list does not allow it" >&2
    bad=1
  fi
done < <(sed -n 's/^.*--- SKIP: \([^ ]*\).*$/\1/p' "$log")
exit "$bad"
