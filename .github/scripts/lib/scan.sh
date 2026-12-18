# shellcheck shell=bash
# Shared by check-agent-names.sh and check-product-citations.sh. A caller calls
# scan_init, calls scan once per PATTERN LABEL FILE, and ends with scan_done.
# Each caller keeps its own skip list.

scan_init() {
  tool=$1
  message=$2
  status=0
}

# scan PATTERN LABEL FILE: print matching lines as LABEL:line. grep exit 0 is a
# hit, 1 is no match, anything else (missing or unreadable file, bad pattern)
# is an error; the check fails on either.
scan() {
  local pattern=$1 label=$2 file=$3 rc=0 hits
  hits=$(grep -nE "$pattern" "$file") || rc=$?
  if ((rc == 0)); then
    printf '%s\n' "$hits" | sed "s|^|$label:|"
    status=1
  elif ((rc != 1)); then
    echo "$tool: cannot scan $file (grep exit $rc)" >&2
    status=2
  fi
}

scan_done() {
  if ((status == 1)); then
    echo "$tool: $message" >&2
  fi
  exit "$status"
}
