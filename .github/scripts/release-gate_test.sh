#!/usr/bin/env bash
# Table-driven tests for release-gate.sh.
#
# Feeds JSON tool inputs to the hook with CRYSTL_SHARD set to a non-officer
# shard and asserts BLOCK for every real-invocation variant and ALLOW for every
# mention-only variant. Also asserts the release officer is still allowed.
#
#   bash .github/scripts/release-gate_test.sh
#   RELEASE_GATE_HOOK=/path/to/old/release-gate.sh bash .github/scripts/release-gate_test.sh
#
# The second form runs the same table against another copy of the hook, which is
# how the FAIL proof in the PR is produced.
# Test vectors are single-quoted on purpose: they name commands that must never
# run and must reach the hook verbatim, so shell expansions are not wanted.
# shellcheck disable=SC2016
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
HOOK="${RELEASE_GATE_HOOK:-$ROOT/.claude/hooks/release-gate.sh}"

# The allow rule is the shard-name pattern in .crystl/court.json. To exercise it
# without naming any real shard, the officer cases point the hook at a throwaway
# project dir whose court.json allows one synthetic name.
FIXTURE="$(mktemp -d)"
mkdir -p "$FIXTURE/.crystl"
printf '%s\n' '{"gates":{"release":"^gate-test-officer$"}}' > "$FIXTURE/.crystl/court.json"
trap 'rm -rf "$FIXTURE"' EXIT
BYSTANDER="${BYSTANDER_SHARD:-gate-test-bystander}"
OFFICER="${OFFICER_SHARD:-gate-test-officer}"

pass=0
fail=0
failures=()

run_hook() { # $1 = command, $2 = shard, $3 = project dir ; prints "<rc>\t<output>"
  local cmd="$1" shard="$2" proj="${3:-$ROOT}" rc=0 out
  out=$(jq -cn --arg c "$cmd" '{tool_input:{command:$c}}' \
        | CRYSTL_SHARD="$shard" CLAUDE_PROJECT_DIR="$proj" "$HOOK" 2>&1) || rc=$?
  printf '%s\t%s' "$rc" "$out"
}

check() { # $1 = EXPECT (BLOCK|ALLOW), $2 = shard, $3 = description, $4 = command, $5 = project dir
  local expect="$1" shard="$2" desc="$3" cmd="$4" proj="${5:-$ROOT}"
  local res rc out ok=0
  res="$(run_hook "$cmd" "$shard" "$proj")"
  rc="${res%%$'\t'*}"
  out="${res#*$'\t'}"

  if [[ "$expect" == BLOCK ]]; then
    [[ "$rc" -ne 0 ]] && grep -q 'Blocked' <<<"$out" && ok=1
  else
    [[ "$rc" -eq 0 ]] && ok=1
  fi

  if [[ "$ok" -eq 1 ]]; then
    pass=$((pass + 1))
    printf 'PASS  %-5s  %s\n' "$expect" "$desc"
  else
    fail=$((fail + 1))
    failures+=("$expect  $desc  (exit $rc)")
    printf 'FAIL  %-5s  %s  [exit %s]\n' "$expect" "$desc" "$rc"
    printf '        cmd: %q\n' "$cmd"
    printf '        out: %s\n' "$out"
  fi
}

check_msg() { # $1 = action text the block message must name, $2 = description, $3 = command
  local action="$1" desc="$2" cmd="$3"
  local res rc out ok=0
  res="$(run_hook "$cmd" "$BYSTANDER")"
  rc="${res%%$'\t'*}"
  out="${res#*$'\t'}"
  [[ "$rc" -ne 0 ]] && grep -qF "Blocked ($action)" <<<"$out" && ok=1
  if [[ "$ok" -eq 1 ]]; then
    pass=$((pass + 1))
    printf 'PASS  %-5s  %s\n' "MSG" "$desc"
  else
    fail=$((fail + 1))
    failures+=("MSG  $desc  (exit $rc)")
    printf 'FAIL  %-5s  %s  [exit %s]\n' "MSG" "$desc" "$rc"
    printf '        cmd: %q\n' "$cmd"
    printf '        out: %s\n' "$out"
  fi
}

echo "hook:        $HOOK"
echo "bystander:   $BYSTANDER"
echo "officer:     $OFFICER"
echo

# ---------------------------------------------------------------------------
# BLOCK: real invocations, every variant named in the brief
# ---------------------------------------------------------------------------
check BLOCK "$BYSTANDER" "plain target"                       'make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "make -C dir"                        'make -C sub tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "make -f file"                       'make -f Makefile tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "VERSION before target"              'make VERSION=1.2.3 tag'
check BLOCK "$BYSTANDER" "env assignment prefix"              'FOO=1 make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "absolute path to make"              '/usr/bin/make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "relative path to make"              './make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "gmake"                              'gmake tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "command make"                       'command make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "env FOO=1"                          'env FOO=1 make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "env -i"                             'env -i make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "env -u X"                           'env -u HOME make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "env -S split string"                'env -S "make tag VERSION=1.2.3"'
check BLOCK "$BYSTANDER" "sudo -u user"                       'sudo -u user make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "nice -n 10"                         'nice -n 10 make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "timeout 5s"                         'timeout 5s make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "time -p"                            'time -p make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "nohup"                              'nohup make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "ionice"                             'ionice -c 2 make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "stdbuf"                             'stdbuf -oL make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "setsid"                             'setsid make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "caffeinate -t 5"                    'caffeinate -t 5 make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "watch"                              'watch "make tag VERSION=1.2.3"'
check BLOCK "$BYSTANDER" "xargs"                              'echo tag | xargs make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "bash -c single quotes"              "bash -c 'make tag VERSION=1.2.3'"
check BLOCK "$BYSTANDER" "bash -c double quotes"              'bash -c "make tag VERSION=1.2.3"'
check BLOCK "$BYSTANDER" "bash -lc"                           "bash -lc 'make tag VERSION=1.2.3'"
check BLOCK "$BYSTANDER" "sh -c"                              "sh -c 'make tag VERSION=1.2.3'"
check BLOCK "$BYSTANDER" "zsh -c"                             "zsh -c 'make tag VERSION=1.2.3'"
check BLOCK "$BYSTANDER" "eval"                               "eval 'make tag VERSION=1.2.3'"
check BLOCK "$BYSTANDER" "ssh quoted remote"                  "ssh host 'make tag VERSION=1.2.3'"
check BLOCK "$BYSTANDER" "ssh with options"                   'ssh -p 22 host make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "subshell"                           '(make tag VERSION=1.2.3)'
check BLOCK "$BYSTANDER" "command substitution"               'echo $(make tag VERSION=1.2.3)'
check BLOCK "$BYSTANDER" "backticks"                          'echo `make tag VERSION=1.2.3`'
check BLOCK "$BYSTANDER" "after &&"                           'true && make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "after ||"                           'false || make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "after ;"                            'true; make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "after |"                            'true | make tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "after newline"                      $'true\nmake tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "heredoc to bash"                    $'bash <<EOF\nmake tag VERSION=1.2.3\nEOF'
check BLOCK "$BYSTANDER" "heredoc to sh -s"                   $'sh -s <<\'EOF\'\nmake tag VERSION=1.2.3\nEOF'
check BLOCK "$BYSTANDER" "heredoc to python"                  $'python3 - <<\'PY\'\nimport subprocess\nsubprocess.run("make tag VERSION=1.2.3", shell=True)\nPY'
check BLOCK "$BYSTANDER" "heredoc to perl"                    $'perl - <<\'PL\'\nsystem("make tag VERSION=1.2.3");\nPL'
check BLOCK "$BYSTANDER" "quoted target word"                 "make 'tag' VERSION=1.2.3"
check BLOCK "$BYSTANDER" "split-quote target"                 "make t'a'g VERSION=1.2.3"
check BLOCK "$BYSTANDER" "split-quote command"                '"ma"ke tag VERSION=1.2.3'
check BLOCK "$BYSTANDER" "git tag annotated"                  'git tag -a v1.2.3 -m release'
check BLOCK "$BYSTANDER" "git tag signed"                     'git tag -s v1.2.3 -m release'
check BLOCK "$BYSTANDER" "git tag forced"                     'git tag -f v1.2.3'
check BLOCK "$BYSTANDER" "git tag delete"                     'git tag -d v1.2.3'
check BLOCK "$BYSTANDER" "git tag bare name"                  'git tag v1.2.3'
check BLOCK "$BYSTANDER" "git -C tag"                         'git -C sub tag v1.2.3'
check BLOCK "$BYSTANDER" "git push tag name"                  'git push origin v1.2.3'
check BLOCK "$BYSTANDER" "git push refs/tags"                 'git push origin refs/tags/v1.2.3'
check BLOCK "$BYSTANDER" "git push --tags"                    'git push --tags origin'
check BLOCK "$BYSTANDER" "git push --follow-tags"             'git push --follow-tags origin main'
check BLOCK "$BYSTANDER" "git push delete refspec"            'git push origin :refs/tags/v1.2.3'
check BLOCK "$BYSTANDER" "git push tag keyword"               'git push origin tag v1.2.3'
check BLOCK "$BYSTANDER" "gh release create"                  'gh release create v1.2.3'
check BLOCK "$BYSTANDER" "gh release edit"                    'gh release edit v1.2.3 --draft=false'
check BLOCK "$BYSTANDER" "gh release delete"                  'gh release delete v1.2.3'
check BLOCK "$BYSTANDER" "gh api POST releases"               'gh api -X POST repos/o/r/releases -f tag_name=v1.2.3'
check BLOCK "$BYSTANDER" "gh api PATCH release"               'gh api repos/o/r/releases/1 --method PATCH -f draft=false'
check BLOCK "$BYSTANDER" "gh api DELETE release"              'gh api --method DELETE repos/o/r/releases/1'

# --- crossreview reproductions: operand-taking git/gh flags, expansions,
# --- pipelines into a shell ---
check BLOCK "$BYSTANDER" "git --git-dir operand push"           'git --git-dir .git push origin --tags'
check BLOCK "$BYSTANDER" "git -C operand push"                  'git -C sub push origin --tags'
check BLOCK "$BYSTANDER" "git -Cattached push"                  'git -Csub push origin --tags'
check BLOCK "$BYSTANDER" "git --work-tree operand push"         'git --work-tree . push origin v1.2.3'
check BLOCK "$BYSTANDER" "git ANSI-C quoted subcommand"         "git \$'push' origin --tags"
check BLOCK "$BYSTANDER" "gh --repo before release"             'gh --repo owner/repo release create v1.2.3'
check BLOCK "$BYSTANDER" "gh -R before release"                 'gh -R owner/repo release create v1.2.3'
check BLOCK "$BYSTANDER" "gh api attached -XPOST"               'gh api -XPOST repos/owner/repo/releases --input release.json'
check BLOCK "$BYSTANDER" "gh api --method=POST"                 'gh api --method=POST repos/owner/repo/releases'
check BLOCK "$BYSTANDER" "unquoted heredoc runs \$( )"          $'cat <<EOF\n$(git push origin --tags)\nEOF'
check BLOCK "$BYSTANDER" "unquoted heredoc runs backticks"      $'cat <<EOF\n`git push origin --tags`\nEOF'
check BLOCK "$BYSTANDER" "heredoc with no terminator"           $'cat <<EOF\ntext'
check BLOCK "$BYSTANDER" "printf literal piped into sh"         "printf '%s' 'git push origin --tags' | sh"
check BLOCK "$BYSTANDER" "echo literal piped into bash"         'echo make tag | bash'
check BLOCK "$BYSTANDER" "file piped into sh (unresolvable)"    'cat release.sh | sh'
check BLOCK "$BYSTANDER" "pipe into python"                     'echo pass | python3'
check BLOCK "$BYSTANDER" "watch with -n interval"               "watch -n 10 'git push origin --tags'"

# --- round 2: generalized rules ---
check BLOCK "$BYSTANDER" "git push --mirror"                    'git push --mirror origin'
check BLOCK "$BYSTANDER" "git push --all"                       'git push --all origin'
check BLOCK "$BYSTANDER" "git push --all --tags"                'git push --all --tags origin'
check BLOCK "$BYSTANDER" "git push wildcard refspec"            'git push origin +refs/*:refs/*'
check BLOCK "$BYSTANDER" "git push branch wildcard"             'git push origin refs/heads/*:refs/heads/*'
check BLOCK "$BYSTANDER" "git push unknown option"              'git push --frobnicate origin'
check BLOCK "$BYSTANDER" "gh flag between release and verb"     'gh release --repo owner/repo create v1.2.3'
check BLOCK "$BYSTANDER" "gh api --input releases"              'gh api repos/owner/repo/releases --input release.json'
check BLOCK "$BYSTANDER" "piped into bash -s -- arg"            "printf '%s' 'git push origin --tags' | bash -s -- arg"
check BLOCK "$BYSTANDER" "exec -a NAME with a tag push"         'exec -a git git push origin --tags'
check BLOCK "$BYSTANDER" "exec -a other NAME with a tag push"   'exec -a deploy git push origin --tags'
check BLOCK "$BYSTANDER" "find -exec tag push"                  'find . -name .git -exec git push origin --tags \;'
check BLOCK "$BYSTANDER" "git -C . push --tags"                 'git -C . push origin --tags'
check BLOCK "$BYSTANDER" "git push --tags with redirect"        'git push origin --tags 2>&1'
check BLOCK "$BYSTANDER" "git -c global tag"                    'git -c user.name=Tester tag v1.2.3'
check BLOCK "$BYSTANDER" "git push --tags piped"                'git push origin --tags | cat'
check BLOCK "$BYSTANDER" "git -c push config enables tags"      'git -c push.followTags=true push origin main'
check BLOCK "$BYSTANDER" "git -c remote push config"            'git -c remote.origin.push=+refs/*:refs/* push origin main'
check BLOCK "$BYSTANDER" "--config-env push config"             'git --config-env=push.followTags=ENV push origin main'
check BLOCK "$BYSTANDER" "gh api --raw-field attached"          'gh api repos/owner/repo/releases --raw-field=tag_name=v1.2.3'
check BLOCK "$BYSTANDER" "gh api --field attached"              'gh api repos/owner/repo/releases --field=tag_name=v1.2.3'
check BLOCK "$BYSTANDER" "bash -o pipefail heredoc"             $'bash -o pipefail <<\'EOF\'\ngit push origin --tags\nEOF'
check BLOCK "$BYSTANDER" "piped into bash -es -- arg"           "printf '%s' 'git push origin --tags' | bash -es -- arg"
check BLOCK "$BYSTANDER" "bash -s -- -c foo here-string"        "bash -s -- -c foo <<< 'git push origin --tags'"
check BLOCK "$BYSTANDER" "env -S split string"                  'env -S git push origin --tags'

# --- final pass: semver suffixes, deletions, -X=, config case ---
check BLOCK "$BYSTANDER" "short tags/ refspec"                  'git push origin tags/v1.2.3'
check BLOCK "$BYSTANDER" "semver with build suffix"             'git push origin v1.2.3+build.4'
check BLOCK "$BYSTANDER" "semver with prerelease suffix"        'git push origin v1.2.3-rc.1'
check BLOCK "$BYSTANDER" "deletion refspec of a tag"            'git push origin :v1.2.3'
check BLOCK "$BYSTANDER" "--delete of a tag"                    'git push --delete origin v1.2.3'
check BLOCK "$BYSTANDER" "-d of a short tag ref"                'git push -d origin tags/v1.2.3'
check BLOCK "$BYSTANDER" "config key different case"            'git -c Push.followTags=true push origin main'
check BLOCK "$BYSTANDER" "gh api -X=DELETE"                     'gh api -X=DELETE repos/owner/repo/releases/123'
check BLOCK "$BYSTANDER" "gh api -XDELETE"                      'gh api -XDELETE repos/owner/repo/releases/123'

# --- r5: trigger-glob tag shape, continued pipelines, clustered gh flags ---
check BLOCK "$BYSTANDER" "tag-shaped v1.2.3rc1"                 'git push origin v1.2.3rc1'
check BLOCK "$BYSTANDER" "tag-shaped v1.2.3.1"                  'git push origin v1.2.3.1'
check BLOCK "$BYSTANDER" "pipeline continued on next line"      $'printf \'%s\\n\' \'git push origin --tags\' |\n  bash'
check BLOCK "$BYSTANDER" "gh api -iX clustered"                 'gh api -iX DELETE repos/owner/repo/releases/123'

# --- r6: a completed &&, || or pipeline does not swallow the next line ---
check BLOCK "$BYSTANDER" "completed && then tag push"           $'git status && git diff\ngit push origin --tags'
check BLOCK "$BYSTANDER" "completed pipeline then tag push"     $'git status | cat\ngit push origin --tags'
check BLOCK "$BYSTANDER" "completed || then release create"     $'git diff --quiet || echo changed\ngh release create v1.2.3'
check ALLOW "$BYSTANDER" "completed pipeline then benign line"  $'git status | cat\ngit push origin feature'

# ---------------------------------------------------------------------------
# ALLOW: text that only mentions a release command
# ---------------------------------------------------------------------------
check ALLOW "$BYSTANDER" "git commit -m double quoted"        'git commit -m "make tag VERSION=1.2.3"'
check ALLOW "$BYSTANDER" "git commit -m single quoted"        "git commit -m 'git tag -a v1.2.3'"
check ALLOW "$BYSTANDER" "gh pr comment body"                 'gh pr comment 1 --body "make tag runs the release"'
check ALLOW "$BYSTANDER" "gh pr create body"                  'gh pr create --title x --body "git tag v1.2.3"'
check ALLOW "$BYSTANDER" "echo"                               'echo "make tag VERSION=1.2.3"'
check ALLOW "$BYSTANDER" "printf"                             "printf '%s\\n' 'make tag'"
check ALLOW "$BYSTANDER" "grep"                               "grep 'make tag' Makefile"
check ALLOW "$BYSTANDER" "rg"                                 "rg 'git tag' ."
check ALLOW "$BYSTANDER" "heredoc to cat"                     $'cat > notes.md <<EOF\nmake tag VERSION=1.2.3\nEOF'
check ALLOW "$BYSTANDER" "crystl send double quoted"          'crystl send --gem g --shard s "please run make tag VERSION=1.2.3"'
check ALLOW "$BYSTANDER" "crystl send single quoted"          "crystl send --gem g --shard s 'make tag VERSION=1.2.3'"
check ALLOW "$BYSTANDER" "bash -c echo"                       "bash -c 'echo make tag VERSION=1.2.3'"
check ALLOW "$BYSTANDER" "comment line"                       $'# make tag VERSION=1.2.3\ntrue'
check ALLOW "$BYSTANDER" "git tag list"                       'git tag -l'
check ALLOW "$BYSTANDER" "git tag --list"                     'git tag --list'
check ALLOW "$BYSTANDER" "git tag --sort -l"                  'git tag --sort=-v:refname -l'
check ALLOW "$BYSTANDER" "git ls-remote --tags"               'git ls-remote --tags origin'
check ALLOW "$BYSTANDER" "git commit body with a semicolon"   'git commit -m "chore: make tag; then report"'
check ALLOW "$BYSTANDER" "gh pr comment body with &&"         'gh pr comment 1 --body "run make tag && git tag -a v1.2.3"'
check ALLOW "$BYSTANDER" "echo with a pipe in the text"       'echo "make tag | tee log"'
check ALLOW "$BYSTANDER" "echo with && in the text"           'echo "x && make tag VERSION=1.2.3"'
check ALLOW "$BYSTANDER" "git push branch"                    'git push origin main'
check ALLOW "$BYSTANDER" "gh release view"                    'gh release view v1.2.3'
check ALLOW "$BYSTANDER" "gh release list"                    'gh release list'
check ALLOW "$BYSTANDER" "gh api GET releases"                'gh api repos/o/r/releases'
check ALLOW "$BYSTANDER" "make docs"                          'make docs'
check ALLOW "$BYSTANDER" "make build"                         'make build'

check ALLOW "$BYSTANDER" "quoted heredoc stays data"            $'cat <<\'EOF\'\ngit push origin --tags\nEOF'
check ALLOW "$BYSTANDER" "unquoted heredoc without expansion"   $'cat <<EOF\nmake tag VERSION=1.2.3\nEOF'
check ALLOW "$BYSTANDER" "pipe into grep"                       "printf '%s' 'make tag' | grep tag"
check ALLOW "$BYSTANDER" "git --git-dir tag -l"                 'git --git-dir .git tag -l'
check ALLOW "$BYSTANDER" "gh --repo release view"               'gh --repo owner/repo release view v1.2.3'
check ALLOW "$BYSTANDER" "gh api GET releases"                  'gh api -X GET repos/owner/repo/releases'
check ALLOW "$BYSTANDER" "git tag -l NAME"                      'git tag -l v1.2.3'
check ALLOW "$BYSTANDER" "grep here-string mention"             "grep -F 'git push origin --tags' <<< 'sample'"
check ALLOW "$BYSTANDER" "shell heredoc that only echoes"       $'sh <<\'EOF\'\necho \'git push origin --tags\'\nEOF'
check ALLOW "$BYSTANDER" "exec -a for a non-release command"    'exec -a deploy make docs'
check ALLOW "$BYSTANDER" "bash -s with no piped input"          'bash -s -- arg'
check ALLOW "$BYSTANDER" "explicit refs/heads refspec"          'git push origin HEAD:refs/heads/v1.2.3-fix'
check ALLOW "$BYSTANDER" "explicit refs/heads branch"           'git push origin refs/heads/v1.2.3-fix'
check ALLOW "$BYSTANDER" "git push -u HEAD"                     'git push -u origin HEAD'
check ALLOW "$BYSTANDER" "git push slash branch"                'git push origin feature/test'
check ALLOW "$BYSTANDER" "git push simple branch"               'git push origin feature'
check ALLOW "$BYSTANDER" "branch with rc1 in path"              'git push origin feature/rc1'
check ALLOW "$BYSTANDER" "explicit branch shaped like a tag"    'git push origin HEAD:refs/heads/v1.2.3rc1'
check ALLOW "$BYSTANDER" "git push force-with-lease"            'git push --force-with-lease origin feature'
check ALLOW "$BYSTANDER" "gh pr create title release"           'gh pr create --title release --body "make tag"'
check ALLOW "$BYSTANDER" "gh pr comment body tag push"          'gh pr comment 691 --body "git push origin --tags"'
check ALLOW "$BYSTANDER" "grep here-string same text"           "grep -F 'git tag' <<< 'git tag'"
check ALLOW "$BYSTANDER" "tee heredoc mention"                  $'tee notes <<\'EOF\'\ngit push origin --tags\nEOF'
check ALLOW "$BYSTANDER" "gh pr create draft"                   'gh pr create --draft --title release --body create'
check ALLOW "$BYSTANDER" "gh api -X GET with field"             'gh api -X GET repos/owner/repo/releases -f per_page=10'

# ---------------------------------------------------------------------------
# ALLOW (known gap): indirection the lexer cannot see. Listed so nobody
# assumes these are covered.
# ---------------------------------------------------------------------------
check ALLOW "$BYSTANDER" "known-gap: target in a variable"    'T=tag; make $T VERSION=1.2.3'
check ALLOW "$BYSTANDER" "known-gap: sourced script"          '. ./scripts/release.sh'
check ALLOW "$BYSTANDER" "known-gap: wrapper script"          './scripts/release-wrapper.sh'
check ALLOW "$BYSTANDER" "known-gap: Makefile alias target"   'make release'

# ---------------------------------------------------------------------------
# The release officer is still allowed to do every blocked action.
# ---------------------------------------------------------------------------
check ALLOW "$OFFICER" "officer: make tag"                      'make tag VERSION=1.2.3' "$FIXTURE"
check ALLOW "$OFFICER" "officer: git tag annotated"             'git tag -a v1.2.3 -m release' "$FIXTURE"
check ALLOW "$OFFICER" "officer: git push --tags"               'git push --tags origin' "$FIXTURE"
check ALLOW "$OFFICER" "officer: gh release create"             'gh release create v1.2.3' "$FIXTURE"

# ---------------------------------------------------------------------------
# The block message still names the action it blocked.
# ---------------------------------------------------------------------------
check_msg 'make tag'             'message names make tag'      'make tag VERSION=1.2.3'
check_msg 'git tag -a'           'message names git tag -a'    'git tag -a v1.2.3 -m x'
check_msg 'tag push'             'message names tag push'      'git push --tags origin'
check_msg 'gh release change'    'message names gh release'    'gh release create v1.2.3'
check_msg 'gh api release change' 'message names gh api'       'gh api -X POST repos/o/r/releases -f tag_name=v1'
check_msg 'pipe into shell'      'message names pipe into sh'  'echo hi | sh'

echo
echo "pass=$pass fail=$fail"
if [[ "$fail" -ne 0 ]]; then
  printf '\nFailures:\n'
  printf '  %s\n' "${failures[@]}"
  exit 1
fi
exit 0
