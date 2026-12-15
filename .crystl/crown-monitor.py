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

--stream is for running once under a long-lived monitor: it keeps polling and
prints one short line per change instead of exiting, so the consumer never
re-arms it. It uses the same wake conditions and the same state cache, so a
restart repeats nothing. If the watcher was gone for longer than
--gap-seconds, the first changes after the gap print as ONE summary line, not
one per item. A quiet poll refreshes the state file's modification time, so a
restart after a quiet hour is not mistaken for an outage. A workflow run in
progress never replaces its last finished result, so a finished-to-finished
change that happens across a run is still reported. A failed read prints nothing. It prints a heartbeat line every
--heartbeat-seconds, and a WARN line when the PR list stays unreadable for
--warn-polls polls in a row, so a stuck watcher cannot pass for a quiet repo.
A fatal error prints a FATAL line and exits 2.

    python3 .crystl/crown-monitor.py          # watch; exit 0 on change
    python3 .crystl/crown-monitor.py --once   # print one snapshot and exit
    python3 .crystl/crown-monitor.py --stream # watch forever, one line per change
                  [--poll-seconds N] [--heartbeat-seconds N]
                  [--gap-seconds N] [--warn-polls N]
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


def _label(v):
    return "closed" if v is None else v[0] if v[0] == "DRAFT" else " ".join(x for x in v[:3] if x)


def stream_line(a, b, k):
    """One short line for a changed key (a, b are its old and new values)."""
    if k.startswith("pr"):
        n = k[2:]
        if a is None:
            return f"#{n} opened {_label(b)} {b[3][:30]}".rstrip()
        if _label(a) == _label(b) and a[3] != b[3]:
            return f"#{n} retitled: {b[3][:40]}"
        return f"#{n} {_label(a)} -> {_label(b)}"
    if isinstance(a, list) or isinstance(b, list):
        x, y = set(a or []), set(b or [])
        return f"{k}: " + " ".join([f"+{i}" for i in sorted(y - x)] + [f"-{i}" for i in sorted(x - y)])[:100]
    return f"{k}: {a} -> {b}"[:120]


def stream(poll, heartbeat, gap_after, warn_polls):
    """Poll forever, one stdout line per change; see the module docstring."""
    base = jload(open(STATE).read()) if os.path.exists(STATE) else None
    now = time.time()
    last_ok = os.path.getmtime(STATE) if base is not None else now
    last_hb, polls, changes, bad_run = now, 0, 0, 0
    print(f"stream start: poll {poll}s heartbeat {heartbeat}s", flush=True)
    while True:
        cur = snap(base)
        now = time.time()
        polls += 1
        if cur is None:
            bad_run += 1                                   # unreadable poll: no report, no state write
            if bad_run % warn_polls == 0:
                print(f"WARN PR list unreadable for {bad_run} polls", flush=True)
        else:
            bad_run = 0
            if base is None:
                save(cur); base = cur
                print(f"armed {len(cur)} items", flush=True)
            else:
                for k in cur:                                  # a run in progress keeps the last finished result
                    if k.startswith("wf:") and cur[k] == "running" and base.get(k) not in (None, "running"):
                        cur[k] = base[k]
                ch = diff(base, cur)
                quiet = False
                for k in cur:                                  # first finished result after a run in progress: baseline it silently
                    if k.startswith("wf:") and base.get(k) == "running" and cur[k] not in (None, "running"):
                        base = dict(base, **{k: cur[k]}); quiet = True
                if ch:
                    keys = [c.split(": ", 1)[0] for c in ch]
                    if now - last_ok > gap_after:
                        print(f"gap {int((now - last_ok) // 60)}m: {len(keys)} changes: "
                              + ", ".join(keys)[:140], flush=True)
                    else:
                        for k in keys:
                            print(stream_line(base.get(k), cur.get(k), k), flush=True)
                    save(cur); base = cur; changes += len(keys)
                elif quiet:
                    save(base)
                else:
                    os.utime(STATE, None)                      # a quiet poll still counts as a successful one
            last_ok = now
        if now - last_hb >= heartbeat:
            open_prs = sum(1 for k in (base or {}) if k.startswith("pr"))
            print(f"hb {time.strftime('%H:%M', time.localtime(now))} polls={polls} "
                  f"changes={changes} open={open_prs}", flush=True)
            last_hb = now
        time.sleep(poll)


def main():
    if "--stream" in sys.argv:
        try:
            stream(flag("--poll-seconds", POLL_SECONDS), flag("--heartbeat-seconds", 1800),
                   flag("--gap-seconds", 600), max(1, flag("--warn-polls", 20)))
        except Exception as e:                            # a dead watcher must not look like a quiet repo
            print(f"FATAL {type(e).__name__}: {e}"[:200], flush=True)
            print(f"FATAL {type(e).__name__}: {e}", file=sys.stderr)
            sys.exit(2)
        return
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
