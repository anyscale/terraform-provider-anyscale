#!/usr/bin/env python3
"""Court crown monitor: a read-only watch that exits when something changes.

Run it as a background task; its exit (with the deltas on stdout) wakes the
crown, which reports and re-arms it. It only reads: `gh`, `git ls-remote`,
`crystl` and the CASES.md file. It never modifies tracked files, GitHub or any
shard; its only write is the gitignored state cache under .court/ (or
$CROWN_MONITOR_STATE), so changes between runs are reported on the next
start instead of being lost.

It wakes on: a PR opening, closing, flipping draft/ready, or (when ready)
changing head, turning CI-red or conflicting; ci.yml on main, sweep.yml,
scheduled-acctest.yml or release.yml not succeeding; a shard awaiting input
or a pending approval or question; a new release tag; and any change to the
"Needs you" section of .court/CASES.md.

A source that cannot be read (non-zero exit, timeout, missing file) is never
treated as a change: it keeps its previous value, and if the PR list itself
cannot be read the whole poll is skipped.

    python3 .crystl/crown-monitor.py          # watch; exit 0 on change
    python3 .crystl/crown-monitor.py --once   # print one snapshot and exit
"""
import hashlib, json, os, re, subprocess, sys, time

WORKFLOWS = ("ci.yml", "sweep.yml", "scheduled-acctest.yml", "release.yml")  # ci.yml is read on main
POLL_SECONDS = 90
MAX_POLLS = 480                      # about 12 hours, then exit quietly
CASES_START, CASES_END = "## Needs you", "## In flight"
GEM = "terraform-provider-anyscale"
PR_LIMIT = 500                       # high enough that the open-PR table covers every open PR


def _root():
    common = subprocess.run(["git", "rev-parse", "--path-format=absolute", "--git-common-dir"],
                            capture_output=True, text=True,
                            cwd=os.path.dirname(os.path.abspath(__file__))).stdout.strip()
    return os.path.dirname(common)   # the main checkout, even from a worktree


ROOT = _root()
COURT = os.path.join(ROOT, ".court")
STATE = os.environ.get("CROWN_MONITOR_STATE") or os.path.join(COURT, "crown-monitor-state.json")


def sh(*cmd, ok=(0,)):
    """Stdout of the command, or None if it failed (an unread source is not a change)."""
    try:
        r = subprocess.run(list(cmd), cwd=ROOT, capture_output=True, text=True, timeout=90)
    except Exception:
        return None
    return r.stdout if r.returncode in ok else None


def jload(text):
    try:
        return json.loads(text) if text is not None else None
    except ValueError:
        return None


def parked():
    """Shards awaiting input, plus pending approvals and open questions (all structured JSON)."""
    out, ok = [], True
    shards = jload(sh("crystl", "shards", "--gem", GEM, "--json"))
    if shards is None:
        ok = False
    else:
        items = shards if isinstance(shards, list) else next(
            (v for v in shards.values() if isinstance(v, list)), [])
        out += [f"awaiting:{x.get('name')}" for x in items if isinstance(x, dict) and x.get("awaitingInput")]
    for cmd, key in (("pending", "pending"), ("askuser", "askuser")):
        d = jload(sh("crystl", cmd, "--json"))
        if not isinstance(d, dict):
            ok = False
            continue
        out += [f"{key}:{x.get('id', i)}" for i, x in enumerate(d.get(key) or [])]
    return sorted(out) if ok else None


def snap(prev):
    """A snapshot dict, or None to skip this poll. Unreadable sources keep their previous value."""
    prs = jload(sh("gh", "pr", "list", "--state", "open", "--json",
                   "number,isDraft,headRefOid,title,mergeable", "--limit", str(PR_LIMIT)))
    if prs is None:
        return None
    s = {}
    for p in prs:
        n = p["number"]; key = f"pr{n}"
        if p["isDraft"]:
            s[key] = ["DRAFT", "", "", p["title"][:50]]
            continue
        flags = []
        checks = sh("gh", "pr", "checks", str(n), ok=(0, 1, 8))     # 1 = failing, 8 = pending
        old = prev.get(key) if prev else None
        if checks is None:
            red = bool(old and "CI-FAIL" in old[2])
        else:
            red = any("\tfail" in l for l in checks.splitlines())
        if red:
            flags.append("CI-FAIL")
        m = p.get("mergeable")
        if m == "CONFLICTING" or (m not in ("MERGEABLE", "CONFLICTING") and old and "CONFLICT" in old[2]):
            flags.append("CONFLICT")
        s[key] = ["READY", p["headRefOid"][:7], " ".join(flags), p["title"][:50]]
    for wf in WORKFLOWS:
        branch = ["--branch", "main"] if wf == "ci.yml" else []
        r = jload(sh("gh", "run", "list", "--workflow", wf, *branch, "--limit", "1",
                     "--json", "conclusion,databaseId"))
        if r is None:
            if prev and "wf:" + wf in prev:
                s["wf:" + wf] = prev["wf:" + wf]
        else:
            s["wf:" + wf] = (r[0]["conclusion"] or "running") if r else None
    try:
        text = open(os.path.join(COURT, "CASES.md")).read()
        m = re.search(re.escape(CASES_START) + r"(.*?)\n" + re.escape(CASES_END), text, re.S)
        s["needs"] = hashlib.sha256((m.group(1) if m else "").encode()).hexdigest()[:8]
    except OSError:
        if prev and "needs" in prev:
            s["needs"] = prev["needs"]
    pk = parked()
    if pk is not None:
        s["parked"] = pk
    elif prev and "parked" in prev:
        s["parked"] = prev["parked"]
    raw = sh("git", "ls-remote", "--tags", "origin", "v*")
    if raw is not None:
        tags = set(re.findall(r"refs/tags/(v\d+\.\d+\.\d+)", raw))
        s["tag"] = max(tags, key=lambda v: tuple(map(int, v[1:].split(".")))) if tags else ""
    elif prev and "tag" in prev:
        s["tag"] = prev["tag"]
    return s


def diff(a, b):
    out = []
    for k in sorted(set(a) | set(b)):
        if a.get(k) != b.get(k) and not (k.startswith("wf:") and "running" in (a.get(k), b.get(k))):
            if k.startswith("pr") and k in a and k in b and a[k][0] == b[k][0] == "DRAFT" and a[k][2] == b[k][2]:
                continue                                  # a draft's head or title moving is noise
            out.append(f"{k}: {a.get(k)} -> {b.get(k)}")
    return out


def table(c):
    return "OPEN NOW: " + "; ".join(
        f"#{k[2:]} {v[0]}{(' ' + v[1]) if v[1] else ''}{(' ' + v[2]) if v[2] else ''}"
        for k, v in sorted(c.items()) if k.startswith("pr"))


def save(cur):
    os.makedirs(os.path.dirname(STATE), exist_ok=True)
    json.dump(cur, open(STATE, "w"))


def flag(name, default):
    return int(sys.argv[sys.argv.index(name) + 1]) if name in sys.argv else default


def main():
    if "--once" in sys.argv:
        cur = snap(None)
        if cur is None:
            print("gh pr list failed; no snapshot", file=sys.stderr); sys.exit(1)
        print(json.dumps(cur, indent=1, sort_keys=True)); print(table(cur))
        return
    poll, polls = flag("--poll-seconds", POLL_SECONDS), flag("--max-polls", MAX_POLLS)
    base = jload(open(STATE).read()) if os.path.exists(STATE) else None   # changes since the last run
    for i in range(polls + 1):
        if i:
            time.sleep(poll)
        cur = snap(base)
        if cur is None:
            continue                                      # unreadable poll: no report, no state write
        if base is None:
            save(cur); base = cur
            print("armed", len(cur), "items;", table(cur), flush=True)
            continue
        ch = diff(base, cur)
        if ch:
            save(cur); print("\n".join(ch)); print(table(cur)); return
    print("NO CHANGE", polls * poll // 3600, "h")


if __name__ == "__main__":
    main()
