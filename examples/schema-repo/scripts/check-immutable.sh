#!/usr/bin/env bash
# check-immutable.sh: fail if a change edits released schema files.
#
# Usage: check-immutable.sh <base-ref> [<schema-root>]
#
# Compares HEAD with the merge base of <base-ref> (the PR's target branch).
# Rules (DESIGN.md Sections 5 and 14):
#   - a released .avsc file is never modified or renamed;
#   - a .avsc file may be deleted only when the same change deletes every
#     file of that major and adds its <EventName>-<major>.retired marker;
#   - a .retired marker is never modified or deleted.
# Adding files is always allowed here; `avro-git-registry check` validates
# them. Prints one line per problem: IMMUTABLE  path  message.
set -euo pipefail

if [[ $# -lt 1 || $# -gt 2 ]]; then
  echo "usage: $0 <base-ref> [<schema-root>]" >&2
  exit 2
fi
base=$1
root=${2:-.}
status=0

fail() {
  echo "IMMUTABLE  $1  $2"
  status=1
}

exists_in() { git cat-file -e "$1:$2" 2>/dev/null; }

# --no-renames: a rename shows as delete + add, so it is caught below.
changes=$(git diff --no-renames --name-status "$base"...HEAD -- "$root")

while IFS=$'\t' read -r st path; do
  [[ -z ${st:-} ]] && continue
  case $path in
    *.avsc | *.retired) ;;
    *) continue ;;
  esac
  case $st in
    A) ;;
    D)
      if [[ $path == *.retired ]]; then
        fail "$path" "retired marker deleted: a retired major number must never come back"
        continue
      fi
      dir=$(dirname "$path")
      file=$(basename "$path")
      if [[ ! $file =~ ^([A-Za-z0-9]+)-([0-9]+)\.([0-9]+)\.avsc$ ]]; then
        fail "$path" "schema file deleted"
        continue
      fi
      event=${BASH_REMATCH[1]}
      major=${BASH_REMATCH[2]}
      marker="$dir/$event-$major.retired"
      if ! exists_in HEAD "$marker" || exists_in "$(git merge-base "$base" HEAD)" "$marker"; then
        fail "$path" "schema file deleted: retire a whole major by deleting all its files and adding $marker in the same change"
        continue
      fi
      if git ls-tree -r --name-only HEAD -- "$dir" | grep -Eq "/$event-$major\.[0-9]+\.avsc$"; then
        fail "$path" "partial retirement: every file of major $major must be deleted together"
      fi
      ;;
    *)
      fail "$path" "released file modified (status $st): never edit a released file; add a new version instead"
      ;;
  esac
done <<<"$changes"

exit $status
