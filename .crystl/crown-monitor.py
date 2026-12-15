#!/usr/bin/env python3
"""Court crown monitor: a read-only watch that exits when something changes.

Run it as a background task; its exit (with the deltas on stdout) wakes the
crown, which reports and re-arms it. It only reads: `gh`, `git ls-remote`,
`crystl shards` and the CASES.md file. It never writes to the repo, GitHub or
any shard. Saved state lives under <repo>/.court/ (gitignored), so changes
between runs are reported on the next start instead of being lost.

It wakes on: an open PR flipping draft/ready or turning red, a failing main
CI or scheduled workflow, a shard waiting on input or approval, a new tag,
and any change to the "Needs you" section of .court/CASES.md.

    python3 .crystl/crown-monitor.py          # watch; exit 0 on change
    python3 .crystl/crown-monitor.py --once   # print one snapshot and exit
"""
import hashlib, json, os, re, subprocess, sys, time

WORKFLOWS = ("ci.yml", "sweep.yml", "scheduled-acctest.yml")  # ci.yml is read on main
POLL_SECONDS = 90
MAX_POLLS = 480                      # about 12 hours, then exit quietly
CASES_START, CASES_END = "## Needs you", "## In flight"
GEM = "terraform-provider-anyscale"
PR_LIMIT = 50


def _root():
    common = subprocess.run(["git", "rev-parse", "--path-format=absolute", "--git-common-dir"],
                            capture_output=True, text=True,
                            cwd=os.path.dirname(os.path.abspath(__file__))).stdout.strip()
    return os.path.dirname(common)   # the main checkout, even from a worktree


ROOT = _root()
COURT = os.path.join(ROOT, ".court")
STATE = os.path.join(COURT, "crown-monitor-state.json")


def sh(*cmd):
    try:
        return subprocess.run(list(cmd), cwd=ROOT, capture_output=True, text=True, timeout=90).stdout
    except Exception:
        return ""


def snap():
    s = {}
    try:
        prs = json.loads(sh("gh", "pr", "list", "--state", "open", "--json", "number,isDraft,headRefOid,title", "--limit", str(PR_LIMIT)))
    except Exception:
        prs = []
    for p in prs:
        n = p["number"]
        failed = any("\tfail" in l for l in sh("gh", "pr", "checks", str(n)).splitlines())
        s[f"pr{n}"] = ("DRAFT" if p["isDraft"] else "READY",
                       p["headRefOid"][:7] if not p["isDraft"] else "",
                       "CI-FAIL" if failed else "", p["title"][:50])
    for wf in WORKFLOWS:
        branch = ["--branch", "main"] if wf == "ci.yml" else []
        try:
            r = json.loads(sh("gh", "run", "list", "--workflow", wf, *branch, "--limit", "1",
                              "--json", "conclusion,databaseId"))
            s["wf:" + wf] = (r[0]["conclusion"] or "running") if r else None
        except Exception:
            pass
    try:
        text = open(os.path.join(COURT, "CASES.md")).read()
    except OSError:
        text = ""
    m = re.search(re.escape(CASES_START) + r"(.*?)\n" + re.escape(CASES_END), text, re.S)
    s["needs"] = hashlib.md5((m.group(1) if m else "").encode()).hexdigest()[:8]
    shards = sh("crystl", "shards", "--gem", GEM)
    s["parked"] = sorted(set(re.findall(r"^\s+(\S+).*?(?:awaiting input|needs you)", shards, re.M)))
    tags = set(re.findall(r"refs/tags/(v\d+\.\d+\.\d+)", sh("git", "ls-remote", "--tags", "origin", "v*")))
    s["tag"] = max(tags, key=lambda v: tuple(map(int, v[1:].split(".")))) if tags else ""
    return s


def norm(x):
    return json.loads(json.dumps(x))


def diff(a, b):
    out = []
    for k in sorted(set(a) | set(b)):
        if a.get(k) != b.get(k) and not (k.startswith("wf:") and "running" in (a.get(k), b.get(k))):
            if k.startswith("pr") and k in a and k in b and a[k][0] == b[k][0] == "DRAFT" and a[k][2] == b[k][2]:
                continue
            out.append(f"{k}: {a.get(k)} -> {b.get(k)}")
    return out


def table(c):
    return "OPEN NOW: " + "; ".join(
        f"#{k[2:]} {v[0]}{(' ' + v[1]) if v[1] else ''}{' CI-FAIL' if v[2] else ''}"
        for k, v in sorted(c.items()) if k.startswith("pr"))


def save(cur):
    os.makedirs(COURT, exist_ok=True)
    json.dump(cur, open(STATE, "w"))


def main():
    cur = norm(snap())
    if "--once" in sys.argv:
        print(json.dumps(cur, indent=1, sort_keys=True))
        print(table(cur))
        return
    saved = norm(json.load(open(STATE))) if os.path.exists(STATE) else None
    if saved is not None:                       # changes since the last run
        ch = diff(saved, cur)
        if ch:
            save(cur); print("\n".join(ch)); print(table(cur)); return
    save(cur); base = cur
    print("armed", len(base), "items;", table(base), flush=True)
    for _ in range(MAX_POLLS):
        time.sleep(POLL_SECONDS)
        cur = norm(snap()); ch = diff(base, cur)
        if ch:
            save(cur); print("\n".join(ch)); print(table(cur)); return
    print("NO CHANGE", MAX_POLLS * POLL_SECONDS // 3600, "h")


if __name__ == "__main__":
    main()
