#!/usr/bin/env bash
# Per-job signing keychain for the self-hosted Mac runner (issue #166).
#
# The runner's launchd job runs in its own security session (SessionCreate),
# where the login keychain stays locked and cannot show UI, so codesign fails
# with errSecInternalComponent. Instead of touching the login keychain, each job
# imports the Developer ID .p12 from the CSC_LINK / CSC_KEY_PASSWORD secrets
# into a keychain of its own, unlocked in the job's own session with a random
# password that exists only for this job, and removes it afterwards.
#
#   mac-signing-keychain.sh create    needs CSC_LINK (base64 .p12), CSC_KEY_PASSWORD, RUNNER_TEMP;
#                                     prints the keychain path and, under Actions,
#                                     exports AO_SIGNING_KEYCHAIN to GITHUB_ENV
#   mac-signing-keychain.sh cleanup   deletes this runner's ao-signing-* keychains and takes
#                                     them off the user search list; never fails
#
# It never changes the default keychain and never touches the login keychain;
# the only shared state it edits is the user keychain search list, where it
# adds its own keychain first and removes it again (also any left behind by a
# job that was killed before its cleanup ran).
set -euo pipefail

PREFIX="ao-signing-"

die() { echo "::error::$*" >&2; exit 1; }

# The user search list, one path per line, without the quotes `security` prints.
search_list() {
  security list-keychains -d user | sed -e 's/^[[:space:]]*"//' -e 's/"[[:space:]]*$//'
}

# Whether a search-list entry is one of our per-job keychains.
is_ours() {
  case "$(basename "$1")" in
    "$PREFIX"*.keychain-db | "$PREFIX"*.keychain) return 0 ;;
    *) return 1 ;;
  esac
}

# Write the user search list: the optional first argument (empty for none),
# then the given base list (one path per line) minus our keychains. Refuses to
# write a list without any of the user's own keychains, so a failed read can
# never drop the login keychain from the list.
write_search_list() {
  local first="$1" base="$2" entry
  local keep=()
  while IFS= read -r entry; do
    [ -n "$entry" ] || continue
    is_ours "$entry" && continue
    keep+=("$entry")
  done <<<"$base"
  [ "${#keep[@]}" -gt 0 ] || { echo "::warning::Keychain search list read back empty; leaving it unchanged." >&2; return 1; }
  if [ -n "$first" ]; then
    security list-keychains -d user -s "$first" "${keep[@]}"
  else
    security list-keychains -d user -s "${keep[@]}"
  fi
}

create() {
  : "${RUNNER_TEMP:?RUNNER_TEMP must be set}"
  [ -n "${CSC_LINK:-}" ] || die "CSC_LINK (base64 Developer ID .p12) is not set."
  [ -n "${CSC_KEY_PASSWORD:-}" ] || die "CSC_KEY_PASSWORD is not set."
  umask 077

  # A job killed before its cleanup may have left one behind.
  cleanup >/dev/null 2>&1 || true

  local kc="$RUNNER_TEMP/${PREFIX}${GITHUB_RUN_ID:-local}-${GITHUB_RUN_ATTEMPT:-1}-$$.keychain-db"
  local password p12
  password="$(openssl rand -hex 32)"
  if [ -n "${GITHUB_ACTIONS:-}" ]; then echo "::add-mask::$password"; fi
  p12="$(mktemp "$RUNNER_TEMP/${PREFIX}p12.XXXXXX")"
  # shellcheck disable=SC2064 # expand now: the path is local to this function
  trap "rm -f '$p12'" EXIT

  printf '%s' "$CSC_LINK" | base64 --decode > "$p12" || die "CSC_LINK is not valid base64."
  security create-keychain -p "$password" "$kc"
  # No settings: no auto-lock timeout and no lock on sleep during a long build.
  security set-keychain-settings "$kc"
  security unlock-keychain -p "$password" "$kc"
  security import "$p12" -k "$kc" -P "$CSC_KEY_PASSWORD" -f pkcs12 \
    -T /usr/bin/codesign -T /usr/bin/security >/dev/null \
    || die "Could not import CSC_LINK with CSC_KEY_PASSWORD."
  rm -f "$p12"
  # Let codesign use the key without a prompt (there is no UI in this session).
  security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$password" "$kc" >/dev/null
  # Remember the list as it was, then put ours first so chain building also
  # finds the intermediates imported with the .p12.
  local original
  original="$(search_list)"
  [ -n "$original" ] || die "Could not read the user keychain search list."
  printf '%s\n' "$original" > "$RUNNER_TEMP/${PREFIX}search-list.orig"
  write_search_list "$kc" "$original" || die "Could not update the user keychain search list."

  if [ -n "${GITHUB_ENV:-}" ]; then echo "AO_SIGNING_KEYCHAIN=$kc" >> "$GITHUB_ENV"; fi
  echo "$kc"
}

cleanup() {
  local entry file original="" current
  if [ -n "${RUNNER_TEMP:-}" ] && [ -f "$RUNNER_TEMP/${PREFIX}search-list.orig" ]; then
    original="$(cat "$RUNNER_TEMP/${PREFIX}search-list.orig")"
  fi
  current="$(search_list 2>/dev/null || true)"
  # Our keychains still on the search list (this job's, or a killed job's).
  while IFS= read -r entry; do
    [ -n "$entry" ] || continue
    is_ours "$entry" || continue
    security delete-keychain "$entry" 2>/dev/null || true
    rm -f "$entry" 2>/dev/null || true
  done <<<"$current"
  # And any file left in this job's temp directory.
  if [ -n "${RUNNER_TEMP:-}" ] && [ -d "$RUNNER_TEMP" ]; then
    for file in "$RUNNER_TEMP/$PREFIX"*; do
      [ -e "$file" ] || continue
      case "$file" in
        *.keychain-db | *.keychain) security delete-keychain "$file" 2>/dev/null || true ;;
      esac
      rm -f "$file" 2>/dev/null || true
    done
  fi
  # Restore the list saved by create; without one, just drop our entries.
  if [ -n "$original" ]; then
    write_search_list "" "$original" 2>/dev/null || true
  else
    current="$(search_list 2>/dev/null || true)"
    if [ -n "$current" ] && grep -q "/${PREFIX}" <<<"$current"; then
      write_search_list "" "$current" 2>/dev/null || true
    fi
  fi
  echo "Keychain search list after cleanup:"
  search_list 2>/dev/null || true
  return 0
}

case "${1:-}" in
  create) create ;;
  cleanup) cleanup ;;
  *) echo "usage: $0 create|cleanup" >&2; exit 2 ;;
esac
