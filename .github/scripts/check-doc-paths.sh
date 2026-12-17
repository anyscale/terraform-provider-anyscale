#!/usr/bin/env bash
# Fail on a broken in-repo file path or relative markdown link in the docs
# that tell contributors and agents where things live.
#
# Scope: CLAUDE.md, AGENTS.md, CONTRIBUTING.md, RELEASING.md, templates/,
# docs/decisions/, docs/deferred/, .github/, .claude/ and the repo's own skills
# under .agents/skills/ (text files only).
#
# Checked:
#   - relative markdown links, resolved against the file's
#     own directory (URLs, mailto: and #anchors are skipped);
#   - inline code spans that read as a repo path: they contain a `/`, and
#     their first component is an entry at the repo root (so `internal/...`,
#     `docs/...`, `.github/...`).
#
# Not flagged, because they are not in-repo paths: API routes (leading `/`),
# registry names and module/dependency paths (`anyscale/anyscale`,
# `github.com/...`), product-repo paths (`backend/...`, `frontend/...`),
# `~/` paths, anything with a placeholder or glob (`<`, `{`, `*`, `$`),
# gitignored generated files (`dist/`, `backend/gen/openapi.json`), and paths
# relative to a directory the text states (their first component is not a
# repo-root entry). A trailing `:line` or `#anchor` is ignored.
#
# Also checked, in CLAUDE.md and AGENTS.md only: a product-repo file:line
# cite (`models.py:1220`, `backend/server/x.py:77`, or a bare `:1246`). A line
# number rots silently; cite the symbol (function, class, field) and keep the
# file path. Fenced blocks are scanned too. A cite of a file tracked in this
# repo is fine and not flagged.
#
# Vendored skills under .claude/skills/ are skipped: they are third-party text
# (see skills-lock.json) whose paths refer to their own bundles. The repo's own
# skills live under .agents/skills/ and are checked, selected by the .claude/
# skills symlinks that point at them. The buildkite-* skills under .agents/ are
# vendored too (not tracked in skills-lock.json), so they are skipped by prefix.
# Links in templates/ are resolved from where the page renders (templates/guides/x.md
# becomes docs/guides/x.md, templates/index.md.tmpl becomes docs/index.md).
# Deliberate exceptions go in doc-paths-allow.txt next to this script.
#
# Usage: check-doc-paths.sh [FILE...]   (default: every in-scope tracked file)
set -euo pipefail

PY=$(cat <<'PYEOF'
import os, re, subprocess, sys

root = subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip()
os.chdir(root)

SCOPE_FILES = {"CLAUDE.md", "AGENTS.md", "CONTRIBUTING.md", "RELEASING.md"}
SCOPE_DIRS = ("templates/", "docs/decisions/", "docs/deferred/", ".github/", ".claude/")
TEXT_EXT = (".md", ".tmpl", ".yml", ".yaml", ".sh", ".txt", ".json", ".hcl")

# Repo-authored skills: the .agents/skills/ directories .claude/skills symlinks.
OWN_SKILLS = tuple(
    os.path.normpath(os.path.join(".claude/skills", target)) + "/"
    for target in (os.readlink(os.path.join(".claude/skills", name))
                   for name in os.listdir(".claude/skills")
                   if os.path.islink(os.path.join(".claude/skills", name)))
)
VENDORED_SKILL_PREFIXES = (".agents/skills/buildkite-",)

def in_scope(p):
    if p.startswith(".claude/skills/"):
        return False
    if p.startswith(".agents/skills/"):
        if p.startswith(VENDORED_SKILL_PREFIXES):
            return False
        return any(p.startswith(r) for r in OWN_SKILLS)
    return (p in SCOPE_FILES or p.startswith(SCOPE_DIRS)) and p.endswith(TEXT_EXT)

args = [a for a in sys.argv[1:]]
if args:
    files = [a for a in args if in_scope(a)]
else:
    out = subprocess.check_output(["git", "ls-files"], text=True).splitlines()
    files = [f for f in out if in_scope(f)]

allow = set()
for l in open(".github/scripts/doc-paths-allow.txt"):
    l = l.split("#")[0].strip()
    if l:
        allow.add(tuple(l.split(None, 1)))

def rendered(f):
    if f == "templates/index.md.tmpl":
        return "docs/index.md"
    if f.startswith("templates/") and f.endswith(".md"):
        return "docs/" + f[len("templates/"):]
    return f

top = set(os.listdir("."))
top.discard(".git")

def ignored(path):
    rc = subprocess.run(["git", "check-ignore", "-q", path]).returncode
    if rc not in (0, 1):
        raise SystemExit(f"git check-ignore failed (exit {rc}) for {path}")
    return rc == 0

LINK = re.compile(r"\[[^\]]*\]\(([^)\s]+)(?:\s+\"[^\"]*\")?\)")
SPAN = re.compile(r"`([^`\n]+)`")
PATHLIKE = re.compile(r"^[A-Za-z0-9_.][A-Za-z0-9_./-]*$")

def exists(p):
    return os.path.exists(p) or ignored(p)

bad = []
for f in sorted(files):
    if not os.path.isfile(f):
        bad.append(f"{f}: cannot read file")
        continue
    base = os.path.dirname(rendered(f))
    in_fence = False
    for n, line in enumerate(open(f, encoding="utf-8", errors="replace"), 1):
        if line.lstrip().startswith("```"):
            in_fence = not in_fence
            continue
        if in_fence:
            continue
        for m in LINK.finditer(line):
            t = m.group(1).split("#")[0]
            if not t or re.match(r"^[A-Za-z][A-Za-z0-9+.-]*:", t) or t.startswith("{{"):
                continue
            if any(c in t for c in "<{*$"):
                continue
            p = os.path.normpath(os.path.join(root if t.startswith("/") else base, t.lstrip("/") if t.startswith("/") else t))
            if not exists(os.path.relpath(p, root) if os.path.isabs(p) else p):
                bad.append(f"{f}:{n}: broken link target {m.group(1)}")
        for m in SPAN.finditer(line):
            s = m.group(1).strip()
            if any(c in s for c in "<{*$ ") or "://" in s or s.startswith(("/", "~")):
                continue
            s = re.sub(r":\d+(-\d+)?$", "", s).split("#")[0].rstrip(".,;)")
            s = s[2:] if s.startswith("./") else s
            if "/" not in s or not PATHLIKE.match(s):
                continue
            if s.split("/")[0] not in top:
                continue
            if not exists(s.rstrip("/")):
                if (f, s) not in allow:
                    bad.append(f"{f}:{n}: path does not exist: {m.group(1)}")

LINE_CITE_FILES = {"CLAUDE.md", "AGENTS.md"}
tracked = set(subprocess.check_output(["git", "ls-files"], text=True).splitlines())
LINE_CITES = [
    re.compile(r"[A-Za-z0-9_./-]+\.(?:py|ts|tsx|proto):\d+(?:-\d+)?"),
    re.compile(r"\b(?:backend|backend_shared_utils|frontend)/[A-Za-z0-9_./-]+:\d+(?:-\d+)?"),
    re.compile(r"`:\d+(?:-\d+)?`"),
]
for f in sorted(files):
    if f not in LINE_CITE_FILES and not f.startswith(".agents/skills/"):
        continue
    if not os.path.isfile(f):
        continue
    for n, line in enumerate(open(f, encoding="utf-8", errors="replace"), 1):
        seen = set()
        for rx in LINE_CITES:
            for m in rx.finditer(line):
                t = m.group(0)
                if re.sub(r":\d+(?:-\d+)?$", "", t.strip("`")) in tracked:
                    continue
                if t in seen or (f, t) in allow:
                    continue
                seen.add(t)
                bad.append(f"{f}:{n}: line cite {t}: cite the symbol, not a line number")

for b in bad:
    print(b)
print(f"doc paths: {len(bad)} broken in {len(files)} files", file=sys.stderr)
sys.exit(1 if bad else 0)
PYEOF
)
exec python3 -I -c "$PY" "$@"
