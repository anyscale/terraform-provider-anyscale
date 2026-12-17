#!/usr/bin/env bash
# PreToolUse guard for releases. Pushing a v*.*.* tag runs release.yml, which
# publishes the GitHub release and the Terraform Registry version, so only the
# court's release officer may create or push tags (through the tag target) or
# change a GitHub release. Reading tags and releases is open to everyone.
#
# The release officer's shard-name pattern lives in .crystl/court.json
# (gates.release). If it is missing or unreadable, nobody may release.
#
# Only a command the shell would actually run counts. The command is lexed into
# words and separators, so quoted text is data: a commit message, PR body,
# `crystl send` message, echo/printf/grep argument, or a heredoc to a plain
# command that merely mentions a release command passes through. Text the shell
# or an interpreter would execute as code is re-lexed: the operand of
# `bash -c`, an `eval` argument, an `ssh` remote command, `watch`, `find -exec`,
# `$( )` and backticks, command substitutions in an unquoted heredoc, and any
# stdin a shell or interpreter reads from a pipe, here-string or heredoc. When
# the lexer cannot be sure (unbalanced quote, unterminated heredoc) it blocks.
#
# Scope: indirect ways to reach a release (a target held in a variable, a
# sourced script, a wrapper script or Makefile target, a file piped into a
# shell) that the lexer cannot resolve are not detected, except that stdin fed
# to a shell blocks rather than guessing. This guards against honest mistakes,
# not a determined bypass.
set -euo pipefail
input="$(cat)"
cmd="$(printf '%s' "${input}" | jq -r '.tool_input.command // empty' 2>/dev/null || true)"
[[ -z "${cmd}" ]] && exit 0

root="${CLAUDE_PROJECT_DIR:-$(git rev-parse --show-toplevel 2>/dev/null || pwd)}"
allowed="$(jq -r '.gates.release // empty' "${root}/.crystl/court.json" 2>/dev/null || true)"
if [[ -n "${allowed}" && "${CRYSTL_SHARD:-}" =~ ${allowed} ]]; then
  exit 0
fi

rc=0
perl - "${cmd}" <<'PERL' || rc=$?
use strict;
use warnings;

my $MSG = "only the court's release officer tags or publishes a release, with make tag VERSION=x.y.z after the maintainer signs off the release. Reading is open: git tag -l, git ls-remote --tags origin, gh release view, gh release list.";

my $WRITE = '';
my $ERR   = '';
our $PIPED_IN = 0;

my %RESERVED = map { $_ => 1 } qw(! { } if then elif else fi while until do done);
my %SHELL    = map { $_ => 1 } qw(bash sh zsh dash ksh fish);
my %INTERP   = map { $_ => 1 } (keys %SHELL, qw(python python2 python3 perl perl6 ruby node nodejs php lua awk gawk mawk sed));
my %OPTS_ARG = (
    env        => { map { $_ => 1 } qw(-u --unset -C --chdir -S --split-string) },
    sudo       => { map { $_ => 1 } qw(-u -g -p -C -D -h -r -t -U -T --user --group --prompt --chdir --host --role --type --other-user --command-timeout) },
    nice       => { map { $_ => 1 } qw(-n --adjustment) },
    ionice     => { map { $_ => 1 } qw(-c -n -p --class --classdata --pid) },
    stdbuf     => { map { $_ => 1 } qw(-i -o -e --input --output --error) },
    timeout    => { map { $_ => 1 } qw(-s --signal -k --kill-after) },
    caffeinate => { map { $_ => 1 } qw(-t -w --timeout --wait) },
    watch      => { map { $_ => 1 } qw(-n --interval) },
    exec       => { map { $_ => 1 } qw(-a) },
    xargs      => { map { $_ => 1 } qw(-I -n -P -L -s -a -d -E --delimiter --max-args --max-procs --max-lines) },
);
my %PREFIX = map { $_ => 1 } qw(env command nohup exec sudo stdbuf setsid caffeinate time nice ionice timeout xargs);

# gh flags that take a value and flags that do not; anything else is unknown.
my %GH_VAL = map { $_ => 1 } qw(
    -R --repo --hostname -X --method -f --field --raw-field -F --input
    -H --header -q --jq -t --template -L --limit -b --body --body-file
    -l --label -a --assignee -m --milestone -r --reviewer --base --head
    --title --notes --notes-file -e --env --cache --interval --source
    --target --description --color --output
);
my %GH_NOARG = map { $_ => 1 } qw(
    -h --help --version --draft --public --prerelease --latest --watch --web
    -w --paginate --silent --verbose -v --yes --confirm --force --admin -i
    --delete-branch --no-maintainer-edit --maintainer-edit --recover --prune
    --clobber --cleanup --no-colors
);

sub basename { my $p = shift; $p =~ s{.*/}{}; return $p; }

sub strip_options {
    my ($w, $argopts) = @_;
    while (@$w) {
        my $x = $w->[0];
        return if $x !~ /^-/ || $x eq '-';
        shift @$w;
        return if $x eq '--';
        my ($name) = $x =~ /^(--?[A-Za-z][A-Za-z0-9-]*)/;
        shift @$w if (defined $name && $argopts->{$name} && $x !~ /=/ && @$w);
    }
}

# --- helpers for embedded code ---
sub match_dollar_paren {
    my ($t, $start) = @_;
    my $n = length $t;
    my $i = $start;
    my $depth = 1;
    while ($i < $n) {
        my $c = substr($t, $i, 1);
        if ($c eq '\\') { $i += 2; next; }
        if ($c eq "'") { my $j = index($t, "'", $i + 1); return (undef, $n + 1) if $j < 0; $i = $j + 1; next; }
        if ($c eq '"') {
            $i++;
            while ($i < $n) {
                my $d = substr($t, $i, 1);
                if ($d eq '\\') { $i += 2; next; }
                if ($d eq '"') { $i++; last; }
                $i++;
            }
            next;
        }
        if ($c eq '(') { $depth++; $i++; next; }
        if ($c eq ')') { $depth--; return (substr($t, $start, $i - $start), $i + 1) if $depth == 0; $i++; next; }
        $i++;
    }
    return (undef, $n + 1);
}

sub match_backtick {
    my ($t, $start) = @_;
    my $n = length $t;
    my $i = $start;
    while ($i < $n) {
        my $c = substr($t, $i, 1);
        if ($c eq '\\') { $i += 2; next; }
        return (substr($t, $start, $i - $start), $i + 1) if $c eq '`';
        $i++;
    }
    return (undef, $n + 1);
}

# Only command substitutions run in an unquoted heredoc body; the rest is data.
sub scan_expansions {
    my ($t) = @_;
    my $n = length $t;
    my $i = 0;
    while ($i < $n) {
        my $c = substr($t, $i, 1);
        if ($c eq '\\') { $i += 2; next; }
        if ($c eq '$' && substr($t, $i + 1, 1) eq '(') {
            my ($inner, $j) = match_dollar_paren($t, $i + 2);
            if (!defined $inner) { $ERR = 'unterminated $( in heredoc'; return; }
            scan($inner); $i = $j; next;
        }
        if ($c eq '`') {
            my ($inner, $j) = match_backtick($t, $i + 1);
            if (!defined $inner) { $ERR = 'unterminated backtick in heredoc'; return; }
            scan($inner); $i = $j; next;
        }
        $i++;
    }
}

# A heredoc fed to a non-shell interpreter is code in another language, which
# this lexer cannot fully parse; fall back to a permissive pattern.
sub scan_foreign {
    my ($body) = @_;
    scan($body);
    $WRITE ||= 'make tag' if $body =~ /(?<![\w.-])make(?![\w-])[^\n;]*?(?<![\w.-])tag(?![\w-])/;
    $WRITE ||= 'git tag'  if $body =~ /(?<![\w.-])git(?![\w-])[^\n;]*?(?<![\w.-])tag(?![\w-])/;
    $WRITE ||= 'tag push' if $body =~ /(?<![\w.-])git(?![\w-])[^\n;]*?push(?![\w-])[^\n]*(?:--tags|--follow-tags|refs\/tags\/|(?:\A|[+:])v?\d+\.\d+\.\d+)/;
    $WRITE ||= 'gh release change' if $body =~ /(?<![\w.-])gh(?![\w-])[^\n;]*?release(?![\w-])[^\n;]*?(?:create|edit|delete|delete-asset|upload)(?![\w-])/;
    $WRITE ||= 'gh api release change' if $body =~ /(?<![\w.-])gh(?![\w-])[^\n;]*?api(?![\w-])[^\n]*?releases[^\n]*(?:POST|PATCH|PUT|DELETE|-f|--field|--raw-field)/;
}

# Normalize a gh method: -X=DELETE, -XDELETE and --method=DELETE all yield DELETE.
sub norm_method {
    my $m = uc(shift // '');
    $m =~ s/^=//;
    return $m;
}

# Parse a shell's own options: clusters (-es), -o NAME / +o NAME, --, -s, -c.
# Returns (reads_stdin, code_operand).
sub shell_options {
    my @a = @_;
    my ($stdin, $code, $script) = (0, undef, 0);
    my $i = 0;
    while ($i < @a) {
        my $x = $a[$i];
        if ($x eq '--') { $i++; last; }
        if ($x eq '-o' || $x eq '+o' || $x eq '-O' || $x eq '+O') { $i += 2; next; }
        if ($x eq '-') { $stdin = 1; $i++; next; }
        if ($x =~ /^-[A-Za-z]*[cs][A-Za-z]*$/) {
            $stdin = 1 if $x =~ /s/;
            if ($x =~ /c/) { return (0, $a[$i + 1] // ''); }
            $i++; next;
        }
        if ($x =~ /^[+-][A-Za-z]/) { $i++; next; }
        $script = 1; $i++;
    }
    while ($i < @a) { if ($a[$i] eq '-') { $stdin = 1; } else { $script = 1; } $i++; }
    return ((!defined $code && ($stdin || !$script)) ? 1 : 0, $code);
}

# Parse an interpreter's options; -c (python) or -e (perl/ruby/node) is code.
sub interp_options {
    my @a = @_;
    my ($stdin, $code, $script) = (0, undef, 0);
    my $end = 0;
    for (my $i = 0; $i < @a; $i++) {
        my $x = $a[$i];
        if (!$end && $x eq '--') { $end = 1; next; }
        if (!$end && $x =~ /^-c(.+)$/s) { $code = $1; last; }
        if (!$end && $x eq '-c') { $code = $a[$i + 1] // ''; last; }
        if (!$end && $x =~ /^-e(.+)$/s) { $code = $1; last; }
        if (!$end && ($x eq '-e' || $x eq '--eval')) { $code = $a[$i + 1] // ''; last; }
        if (!$end && $x eq '-') { $stdin = 1; next; }
        if (!$end && $x =~ /^-[A-Za-z]/) { next; }
        $script = 1;
    }
    return ((!defined $code && ($stdin || !$script)) ? 1 : 0, $code);
}

# A tag name the release workflow triggers on: the "v*.*.*" glob (v, then
# anything without '/', a dot, anything without '/', a dot, anything without '/').
sub tag_shaped {
    my $n = shift;
    return $n =~ m{\Av[^/]*\.[^/]*\.[^/]*\z} ? 1 : 0;
}

# A git config override on the command line that makes push reach tags.
sub cfg_is_push {
    my $v = shift;
    my ($key) = split /=/, $v, 2;
    $key = lc($key // '');                      # git config keys are case-insensitive
    return 1 if $key =~ /^push\./ || $key =~ /^remote\.[^.]+\.(?:push|mirror|tagopt)$/;
    return 0;
}

# push_is_write: fail safe. Any refspec that could name a tag, any wildcard, or
# any option this does not recognize blocks; plain branch pushes pass.
sub push_is_write {
    my @a = @_;
    my %safe = map { $_ => 1 } qw(
        --dry-run -n --porcelain --verbose -v --quiet -q --set-upstream -u
        --progress --no-progress --atomic --no-atomic --prune --no-verify
        --verify --force -f --thin --no-thin --ipv4 --ipv6 --delete -d
        --no-recurse-submodules
    );
    for my $x (@a) {
        return 1 if $x =~ /^--(?:mirror|all|tags|follow-tags)$/;
        return 1 if $x eq 'tag';
        return 1 if $x =~ m{refs/tags/};
        return 1 if $x =~ /\*/;
        # Check both sides of a src:dst refspec. An explicit refs/heads side is
        # a branch; a tags/ side, or a side shaped like a full semver (with
        # optional pre-release and build suffixes), is a tag. An empty source
        # is a deletion of the destination.
        {
            my $r = $x; $r =~ s/^\+//;
            for my $side (split /:/, $r, 2) {
                next if $side eq '';
                next if $side =~ m{\Arefs/heads/};
                return 1 if $side =~ m{\A(?:refs/)?tags/};
                return 1 if tag_shaped($side);
            }
        }
        if ($x =~ /^--/) {
            (my $o = $x) =~ s/=.*//;
            next if $safe{$o} || $o =~ /^--force-with-lease/ || $o =~ /^--recurse-submodules/ || $o =~ /^--signed/ || $o =~ /^--push-option/;
            return 1;
        }
        if ($x =~ /^-/) { next if $safe{$x}; return 1; }
    }
    return 0;
}

sub run_command {
    my ($words, $inputs) = @_;
    my @w = grep { length } @$words;

    # Command substitutions run in every unquoted heredoc; here-strings were
    # already expanded when their word was parsed.
    for my $h (@$inputs) {
        next if $h->{herestring};
        next unless defined $h->{body} && length $h->{body};
        scan_expansions($h->{body}) unless $h->{quoted};
    }

    my $stdin_text;
    my $has_stdin_text = 0;
    for my $h (@$inputs) {
        if ($h->{herestring}) { $has_stdin_text = 1; $stdin_text = $h->{body}; }
    }

    my $stdin_code = sub {        # $1 = shell|interp, reads stdin, scans its input
        my ($kind) = @_;
        if ($PIPED_IN) { $WRITE ||= 'pipe into shell'; return 1; }
        my @texts;
        push @texts, $stdin_text if $has_stdin_text;
        for my $h (@$inputs) {
            next if $h->{herestring};
            push @texts, $h->{body} if defined $h->{body} && length $h->{body};
        }
        for my $t (@texts) {
            if ($kind eq 'shell') { scan($t); } else { scan_foreign($t); }
        }
        return 1;
    };

    while (@w) {
        if ($w[0] =~ /^[A-Za-z_][A-Za-z0-9_]*=/) { shift @w; next; }
        my $b = basename($w[0]);
        if ($RESERVED{$b} || $b eq '{' || $b eq '}') { shift @w; next; }
        if ($b eq 'command' && @w > 1 && $w[1] =~ /^-[vV]$/) { return; }
        if ($b eq 'env') {
            shift @w;
            while (@w) {
                my $x = $w[0];
                if ($x eq '-S' || $x eq '--split-string') {
                    shift @w; my $arg = shift @w // '';
                    scan(join(' ', $arg, @w));      # split string plus trailing argv
                    return;
                }
                if ($x =~ /^--split-string=(.*)$/s) { shift @w; scan(join(' ', $1, @w)); return; }
                last if ($x !~ /^-/ || $x eq '-');
                shift @w;
                last if $x eq '--';
                my ($name) = $x =~ /^(--?[A-Za-z][A-Za-z0-9-]*)/;
                shift @w if (defined $name && $OPTS_ARG{env}{$name} && $x !~ /=/ && @w);
            }
            next;
        }
        if ($b eq 'timeout') {
            shift @w; strip_options(\@w, $OPTS_ARG{timeout});
            shift @w if @w;                       # the duration
            next;
        }
        if ($b eq 'watch') {
            shift @w; strip_options(\@w, $OPTS_ARG{watch});
            if (@w) {
                if ($PIPED_IN) { $WRITE ||= 'pipe into shell'; return; }
                scan(join(' ', @w));
            }
            return;
        }
        if ($b eq 'xargs') {
            shift @w; strip_options(\@w, $OPTS_ARG{xargs});
            run_command(\@w, []);
            return;
        }
        if ($PREFIX{$b}) {
            shift @w;
            strip_options(\@w, $OPTS_ARG{$b} || {});
            next;
        }
        last;
    }
    return unless @w;

    my $cmd = basename($w[0]);
    my @args = @w[1 .. $#w];

    if ($SHELL{$cmd}) {
        my ($reads, $code) = shell_options(@args);
        if (defined $code) { scan($code); return; }
        $stdin_code->('shell') if $reads;
        return;
    }
    if ($INTERP{$cmd}) {
        my ($reads, $code) = interp_options(@args);
        if (defined $code) { scan($code); return; }
        $stdin_code->('interp') if $reads;
        return;
    }
    if ($cmd eq 'eval') {
        scan(join(' ', @args)) if @args;
        return;
    }
    if ($cmd eq 'ssh') {
        my @a = @args;
        my %witharg = map { $_ => 1 } qw(-p -i -o -l -J -F -L -R -D -W -b -c -e -m -O -Q -S -B -E -I);
        while (@a) {
            last if $a[0] !~ /^-/;
            my $o = shift @a;
            shift @a if ($witharg{$o} && @a);
        }
        shift @a if @a;                            # host
        scan(join(' ', @a)) if @a;
        return;
    }
    if ($cmd eq 'find') {
        for my $k (0 .. $#args) {
            next unless $args[$k] =~ /^-(?:exec|execdir|ok|okdir)$/;
            my @sub;
            for (my $j = $k + 1; $j < @args; $j++) {
                last if $args[$j] eq ';' || $args[$j] eq '+';
                push @sub, $args[$j];
            }
            run_command(\@sub, []) if @sub;
        }
        return;
    }
    if ($cmd eq 'make' || $cmd eq 'gmake') {
        $WRITE ||= 'make tag' if grep { $_ eq 'tag' } @args;
        return;
    }
    if ($cmd eq 'git') {
        my $cfg_push = 0;
        my $k = 0;
        while ($k < @args) {
            my $x = $args[$k];
            if ($x eq '-c' || $x eq '--config-env') {
                $cfg_push = 1 if cfg_is_push($args[$k + 1] // '');
                $k += 2; next;
            }
            if ($x =~ /^-c(.+)$/s) { $cfg_push = 1 if cfg_is_push($1); $k++; next; }
            if ($x =~ /^--config-env=(.*)$/s) { $cfg_push = 1 if cfg_is_push($1); $k++; next; }
            if ($x eq '-C' || $x eq '--git-dir' || $x eq '--work-tree'
                || $x eq '--namespace' || $x eq '--exec-path' || $x eq '--attr-source') { $k += 2; next; }
            if ($x =~ /^-C./) { $k++; next; }
            if ($x =~ /^--(?:git-dir|work-tree|namespace|exec-path|attr-source)=/) { $k++; next; }
            if ($x =~ /^--/) { $k++; next; }
            if ($x eq '-p' || $x eq '-P') { $k++; next; }
            last;
        }
        my $sub = $args[$k] // '';
        my @rest = ($k < $#args) ? @args[$k + 1 .. $#args] : ();
        if ($sub eq 'tag') {
            my $first = $rest[0] // '';
            my %ro = map { $_ => 1 } qw(-l --list -v --verify -i --ignore-case --column --no-column);
            my $readonly = ($first eq '') || $ro{$first}
                || $first =~ /^(?:-n\d*|--(?:contains|no-contains|points-at|merged|no-merged|sort|format))(?:=|\z)/;
            $WRITE ||= 'git tag ' . $first unless $readonly;
            return;
        }
        if ($sub eq 'push') {
            $WRITE ||= 'tag push' if $cfg_push || push_is_write(@rest);
            return;
        }
        return;
    }
    if ($cmd eq 'gh') {
        my @pos;
        my $unknown = 0;
        my $method = '';
        my $fields = 0;
        for (my $j = 0; $j < @args; $j++) {
            my $x = $args[$j];
            if ($x =~ /^--([A-Za-z][A-Za-z0-9-]*)(?:=(.*))?$/s) {
                my ($name, $val) = ($1, $2);
                my $opt = "--$name";
                if (defined $val) {
                    $method = norm_method($val) if $opt eq '--method';
                    $fields = 1 if $opt eq '--input' || $opt eq '--field' || $opt eq '--raw-field';
                } elsif ($GH_VAL{$opt}) {
                    my $v = $args[++$j];
                    $method = norm_method($v) if $opt eq '--method';
                    $fields = 1 if $opt eq '--input' || $opt eq '--field' || $opt eq '--raw-field';
                } elsif (!$GH_NOARG{$opt}) {
                    $unknown = 1;
                }
                next;
            }
            if ($x =~ /^-([A-Za-z].*)$/s) {
                my $chars = $1;
                while (length $chars) {
                    my $c = substr($chars, 0, 1, '');     # take one cluster letter
                    my $opt = "-$c";
                    if ($GH_VAL{$opt}) {
                        my $v = length $chars ? $chars : $args[++$j];
                        $chars = '';
                        $method = norm_method($v) if $opt eq '-X';
                        $fields = 1 if $opt eq '-f' || $opt eq '-F';
                    } elsif (!$GH_NOARG{$opt}) {
                        $unknown = 1;
                    }
                }
                next;
            }
            push @pos, $x;
        }
        my $sub = $pos[0] // '';
        my $write = sub { my $p = shift; $p =~ /^(?:create|edit|delete|delete-asset|upload)$/ };
        if ($sub eq 'release' && @pos >= 2 && $write->($pos[1])) {
            $WRITE ||= 'gh release change';
            return;
        }
        if ($unknown && grep { $_ eq 'release' } @args) {
            my $seen = 0;
            for my $x (@args) {
                if ($x eq 'release') { $seen = 1; next; }
                if ($seen && $write->($x)) { $WRITE ||= 'gh release change'; return; }
            }
        }
        if ($sub eq 'api') {
            my $releases = grep { m{/releases(?:/|\z|\?)} } @pos;
            my $write_method = ($method =~ /^(?:POST|PATCH|PUT|DELETE)$/) ? 1 : 0;
            my $explicit_get = ($method eq 'GET') ? 1 : 0;
            if ($releases && ($write_method || ($fields && !$explicit_get))) {
                $WRITE ||= 'gh api release change';
            }
        }
        return;
    }
}

# --- lexer ---
sub scan {
    my ($text) = @_;
    my $n = length $text;
    my $i = 0;
    my @words;
    my @prev_words;
    my @inputs;
    my $word = '';
    my $in_word = 0;
    my $expect_target = 0;
    my $expect_stdin_word = 0;
    my $last_sep = ';';

    my $finish_word = sub {
        if ($expect_stdin_word) {
            push @inputs, { herestring => 1, quoted => 0, body => $word };
            $word = ''; $in_word = 0; $expect_stdin_word = 0;
            return;
        }
        if ($in_word || $expect_target) {
            push @words, $word unless $expect_target;
            $expect_target = 0;
        }
        $word = ''; $in_word = 0;
    };
    my $flush = sub {
        $finish_word->();
        if (@words || @inputs) {
            $PIPED_IN = ($last_sep eq '|' && @prev_words) ? 1 : 0;
            run_command([@words], [@inputs]);
            @prev_words = @words if @words;
        }
        @words = (); @inputs = ();
    };
    my $add = sub { my $x = shift; $word .= $x; $in_word = 1; };

    while ($i < $n) {
        my $c = substr($text, $i, 1);

        if ($c eq ' ' || $c eq "\t" || $c eq "\r") { $finish_word->(); $i++; next; }

        if ($c eq "\n") {
            # A newline continues the command only when |, && or || was the
            # last token on the line; otherwise the right-hand side is done.
            if (!@inputs && !@words && !$in_word
                && ($last_sep eq '|' || $last_sep eq '&&' || $last_sep eq '||')) {
                $i++; next;
            }
            $finish_word->();
            for my $h (@inputs) {
                next if $h->{herestring};
                my $body = '';
                my $found = 0;
                while ($i + 1 < $n) {
                    my $nl = index($text, "\n", $i + 1);
                    $nl = $n if $nl < 0;
                    my $line = substr($text, $i + 1, $nl - $i - 1);
                    $i = $nl;
                    my $cmp = $line; $cmp =~ s/^\t+// if $h->{strip};
                    if ($cmp eq $h->{delim}) { $found = 1; last; }
                    $body .= $line . "\n";
                }
                if (!$found) { $ERR = 'unterminated heredoc'; return; }
                $h->{body} = $body;
            }
            $PIPED_IN = 0;
            run_command([@words], [@inputs]) if @words || @inputs;
            @prev_words = @words if @words;
            @words = (); @inputs = ();
            $last_sep = ';';
            $i++;
            next;
        }

        if ($c eq '#') {
            my $prev = $i > 0 ? substr($text, $i - 1, 1) : '';
            if ($prev eq '' || $prev =~ /[\s;&|()]/) {
                my $nl = index($text, "\n", $i);
                $i = ($nl < 0) ? $n : $nl;
                next;
            }
        }

        if ($c eq "'") {
            my $j = index($text, "'", $i + 1);
            if ($j < 0) { $ERR = 'unterminated single quote'; return; }
            $add->(substr($text, $i + 1, $j - $i - 1));
            $i = $j + 1; next;
        }

        if ($c eq '"') {
            $i++;
            my $closed = 0;
            while ($i < $n) {
                my $d = substr($text, $i, 1);
                if ($d eq '\\') {
                    my $e = substr($text, $i + 1, 1);
                    if ($e eq '$' || $e eq '`' || $e eq '"' || $e eq '\\') { $add->($e); $i += 2; next; }
                    if ($e eq "\n") { $i += 2; next; }
                    $add->($d); $i++; next;
                }
                if ($d eq '"') { $i++; $closed = 1; last; }
                if ($d eq '$' && substr($text, $i + 1, 1) eq '(') {
                    my ($inner, $j) = match_dollar_paren($text, $i + 2);
                    if (!defined $inner) { $ERR = 'unterminated $( in double quotes'; return; }
                    scan($inner); $i = $j; next;
                }
                if ($d eq '`') {
                    my ($inner, $j) = match_backtick($text, $i + 1);
                    if (!defined $inner) { $ERR = 'unterminated backtick in double quotes'; return; }
                    scan($inner); $i = $j; next;
                }
                $add->($d); $i++;
            }
            if (!$closed) { $ERR = 'unterminated double quote'; return; }
            next;
        }

        if ($c eq '\\') {
            my $e = substr($text, $i + 1, 1);
            if ($e eq "\n") { $i += 2; next; }
            $add->($e); $i += 2; next;
        }

        if ($c eq '$' && substr($text, $i + 1, 1) eq "'") {
            my $j = index($text, "'", $i + 2);
            if ($j < 0) { $ERR = 'unterminated $\''; return; }
            $add->(substr($text, $i + 2, $j - $i - 2));
            $i = $j + 1; next;
        }

        if ($c eq '$' && substr($text, $i + 1, 1) eq '(') {
            my ($inner, $j) = match_dollar_paren($text, $i + 2);
            if (!defined $inner) { $ERR = 'unterminated $('; return; }
            scan($inner); $i = $j; $in_word = 1; next;
        }

        if ($c eq '`') {
            my ($inner, $j) = match_backtick($text, $i + 1);
            if (!defined $inner) { $ERR = 'unterminated backtick'; return; }
            scan($inner); $i = $j; $in_word = 1; next;
        }

        if ($c eq '<' || $c eq '>') {
            if ($c eq '<' && substr($text, $i, 3) eq '<<<') {
                $i += 3;
                while ($i < $n && substr($text, $i, 1) =~ /[ \t]/) { $i++; }
                $finish_word->();
                $expect_stdin_word = 1;
                next;
            }
            if ($c eq '<' && substr($text, $i, 3) =~ /^<<-/) {
                $i += 3;
                while ($i < $n && substr($text, $i, 1) =~ /[ \t]/) { $i++; }
                my $q = substr($text, $i, 1);
                my ($delim, $quoted) = ('', 0);
                if ($q eq "'" || $q eq '"') {
                    my $j = index($text, $q, $i + 1);
                    if ($j < 0) { $ERR = 'unterminated heredoc delimiter'; return; }
                    $delim = substr($text, $i + 1, $j - $i - 1);
                    $i = $j + 1; $quoted = 1;
                } else {
                    while ($i < $n && substr($text, $i, 1) =~ /[^\s;&|()<>]/) { $delim .= substr($text, $i, 1); $i++; }
                }
                if ($delim eq '') { $ERR = 'heredoc without a delimiter'; return; }
                $finish_word->();
                push @inputs, { delim => $delim, strip => 1, quoted => $quoted, body => '' };
                next;
            }
            if ($c eq '<' && substr($text, $i, 2) eq '<<') {
                $i += 2;
                while ($i < $n && substr($text, $i, 1) =~ /[ \t]/) { $i++; }
                my $q = substr($text, $i, 1);
                my ($delim, $quoted) = ('', 0);
                if ($q eq "'" || $q eq '"') {
                    my $j = index($text, $q, $i + 1);
                    if ($j < 0) { $ERR = 'unterminated heredoc delimiter'; return; }
                    $delim = substr($text, $i + 1, $j - $i - 1);
                    $i = $j + 1; $quoted = 1;
                } else {
                    while ($i < $n && substr($text, $i, 1) =~ /[^\s;&|()<>]/) { $delim .= substr($text, $i, 1); $i++; }
                }
                if ($delim eq '') { $ERR = 'heredoc without a delimiter'; return; }
                $finish_word->();
                push @inputs, { delim => $delim, strip => 0, quoted => $quoted, body => '' };
                next;
            }
            $finish_word->();
            $i++;
            if ($i < $n && (substr($text, $i, 1) eq $c || substr($text, $i, 1) eq '&' || substr($text, $i, 1) eq '|')) { $i++; }
            $expect_target = 1;
            next;
        }

        if ($c =~ /[;&|()]/) {
            $finish_word->();
            my $double = (($c eq '&' || $c eq '|' || $c eq ';') && $i + 1 < $n && substr($text, $i + 1, 1) eq $c);
            my $sep = ';';
            if ($c eq '|' && !$double) { $sep = '|'; }
            elsif ($double && ($c eq '&' || $c eq '|')) { $sep = $c x 2; }   # && or ||
            $i += $double ? 2 : 1;
            $flush->();
            $last_sep = $sep;
            next;
        }

        $add->($c); $i++;
    }
    $flush->();
}

scan($ARGV[0] // '');

if ($ERR) {
    print STDERR "Blocked (unparseable command): $MSG ($ERR)\n";
    exit 2;
}
if ($WRITE) {
    print STDERR "Blocked ($WRITE): $MSG\n";
    exit 2;
}
exit 0;
PERL

if [[ "${rc}" -ne 0 ]]; then
  if [[ "${rc}" -ne 2 ]]; then
    echo "Blocked (unparseable command): release-gate could not evaluate this command. Re-run it as a plain command, or ask the release officer. (release-gate exit ${rc})" >&2
  fi
  exit 2
fi
exit 0
