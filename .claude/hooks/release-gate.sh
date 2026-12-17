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
# or an interpreter would execute as code -- the operand of `bash -c`, an
# `eval` argument, an `ssh` remote command, `watch`, `$( )` and backticks, and
# a heredoc fed to a shell or interpreter -- is re-lexed. When the lexer cannot
# be sure (unbalanced quote, unterminated heredoc) it blocks.
#
# Scope: indirect ways to reach a release (a target held in a variable, a
# sourced script, a wrapper script or Makefile target) are not detected. This
# guards against honest mistakes, not a determined bypass.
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

my $MSG = "Blocked: only the court's release officer tags or publishes a release, with make tag VERSION=x.y.z after the maintainer signs off the release. Reading is open: git tag -l, git ls-remote --tags origin, gh release view, gh release list.";

my $WRITE = '';
my $ERR   = '';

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
    xargs      => { map { $_ => 1 } qw(-I -n -P -L -s -a -d -E --delimiter --max-args --max-procs --max-lines) },
);
my %PREFIX = map { $_ => 1 } qw(env command nohup exec sudo stdbuf setsid caffeinate time nice ionice timeout xargs);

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
sub match_dollar_paren {                 # ($text, index after "$(") -> (inner, next)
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

sub match_backtick {                     # ($text, index after "...") -> (inner, next)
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

# A heredoc fed to an interpreter is code in another language, which this lexer
# cannot fully parse; fall back to a permissive pattern so a command inside it
# is still caught.
sub scan_foreign {
    my ($body) = @_;
    scan($body);
    $WRITE ||= 'make tag' if $body =~ /(?<![\w.-])make(?![\w-])[^\n;]*?(?<![\w.-])tag(?![\w-])/;
    $WRITE ||= 'git tag'  if $body =~ /(?<![\w.-])git(?![\w-])[^\n;]*?(?<![\w.-])tag(?![\w-])/;
    $WRITE ||= 'tag push' if $body =~ /(?<![\w.-])git(?![\w-])[^\n;]*?push(?![\w-])[^\n]*(?:--tags|--follow-tags|refs\/tags\/|(?:\A|[+:])v?\d+\.\d+\.\d+)/;
    $WRITE ||= 'gh release change' if $body =~ /(?<![\w.-])gh(?![\w-])[^\n;]*?release(?![\w-])[^\n;]*?(?:create|edit|delete|delete-asset|upload)(?![\w-])/;
    $WRITE ||= 'gh api release change' if $body =~ /(?<![\w.-])gh(?![\w-])[^\n;]*?api(?![\w-])[^\n]*?releases[^\n]*(?:POST|PATCH|PUT|DELETE|-f|--field|--raw-field)/;
}

sub run_command {
    my ($words, $heredocs) = @_;
    my @w = grep { length } @$words;

    my $scan_bodies = sub {
        for my $h (@$heredocs) { scan_foreign($h->{body}) if defined $h->{body} && length $h->{body}; }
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
                if ($x eq '-S' || $x eq '--split-string') { shift @w; my $arg = shift @w; scan($arg) if defined $arg; next; }
                if ($x =~ /^--split-string=(.*)$/s) { shift @w; scan($1); next; }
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
            shift @w; strip_options(\@w, {});
            scan(join(' ', @w)) if @w;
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
        my $ci;
        for my $k (1 .. $#w) { if ($w[$k] eq '-c' || $w[$k] =~ /^-[A-Za-z]*c[A-Za-z]*$/) { $ci = $k; last; } }
        if (defined $ci && $ci < $#w) { scan($w[$ci + 1]); }
        else { $scan_bodies->(); }
        return;
    }
    if ($INTERP{$cmd}) {
        my $ci;
        for my $k (1 .. $#w) { if ($w[$k] eq '-c' || $w[$k] eq '-e' || $w[$k] =~ /^-[A-Za-z]*[ce][A-Za-z]*$/) { $ci = $k; last; } }
        if (defined $ci && $ci < $#w) { scan($w[$ci + 1]); }
        else { $scan_bodies->(); }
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
    if ($cmd eq 'make' || $cmd eq 'gmake') {
        $WRITE ||= 'make tag' if grep { $_ eq 'tag' } @args;
        return;
    }
    if ($cmd eq 'git') {
        my $k = 0;
        while ($k < @args) {
            my $x = $args[$k];
            if ($x eq '-C' || $x eq '-c') { $k += 2; next; }
            if ($x =~ /^--(?:git-dir|work-tree|namespace|exec-path|attr-source)(?:=|$)/) { $k++; next; }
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
            for my $x (@rest) {
                if ($x eq '--tags' || $x eq '--follow-tags' || $x eq 'tag'
                    || $x =~ m{refs/tags/} || $x =~ /(?:\A|[+:])v?\d+\.\d+\.\d+/) {
                    $WRITE ||= 'tag push';
                    last;
                }
            }
            return;
        }
        return;
    }
    if ($cmd eq 'gh') {
        if (@w >= 3 && $w[1] eq 'release'
            && $w[2] =~ /^(?:create|edit|delete|delete-asset|upload)$/) {
            $WRITE ||= 'gh release change';
            return;
        }
        if (@w >= 2 && $w[1] eq 'api') {
            my $releases = 0;
            my $method   = '';
            my $fields   = 0;
            for my $k (2 .. $#w) {
                my $x = $w[$k];
                $releases = 1 if $x =~ m{/releases(?:/|\z|\?)};
                if ($x =~ /^(?:-X|--method)$/ && defined $w[$k + 1]) { $method = uc $w[$k + 1]; }
                elsif ($x =~ /^--method=(.*)$/) { $method = uc $1; }
                elsif ($x =~ /^(?:-f|--field|--raw-field|-F)(?:=|$)/) { $fields = 1; }
            }
            $WRITE ||= 'gh api release change'
                if $releases && ($method =~ /^(?:POST|PATCH|PUT|DELETE)$/ || $fields);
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
    my @pending;
    my $word = '';
    my $in_word = 0;
    my $expect_target = 0;

    my $finish_word = sub {
        if ($in_word || $expect_target) {
            push @words, $word unless $expect_target;
            $expect_target = 0;
        }
        $word = ''; $in_word = 0;
    };
    my $flush = sub {
        $finish_word->();
        run_command([@words], [@pending]) if @words || @pending;
        @words = (); @pending = ();
    };
    my $add = sub { my $x = shift; $word .= $x; $in_word = 1; };

    while ($i < $n) {
        my $c = substr($text, $i, 1);

        if ($c eq ' ' || $c eq "\t" || $c eq "\r") { $finish_word->(); $i++; next; }

        if ($c eq "\n") {
            $finish_word->();
            for my $h (@pending) {
                my $body = '';
                while ($i + 1 < $n) {
                    my $nl = index($text, "\n", $i + 1);
                    $nl = $n if $nl < 0;
                    my $line = substr($text, $i + 1, $nl - $i - 1);
                    $i = $nl;
                    my $cmp = $line; $cmp =~ s/^\t+// if $h->{strip};
                    last if $cmp eq $h->{delim};
                    $body .= $line . "\n";
                }
                $h->{body} = $body;
            }
            run_command([@words], [@pending]) if @words || @pending;
            @words = (); @pending = ();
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
            if ($c eq '<' && substr($text, $i, 3) =~ /^<<-/) {
                $i += 3;
                while ($i < $n && substr($text, $i, 1) =~ /[ \t]/) { $i++; }
                my $q = substr($text, $i, 1);
                my $delim = '';
                if ($q eq "'" || $q eq '"') {
                    my $j = index($text, $q, $i + 1);
                    if ($j < 0) { $ERR = 'unterminated heredoc delimiter'; return; }
                    $delim = substr($text, $i + 1, $j - $i - 1);
                    $i = $j + 1;
                } else {
                    while ($i < $n && substr($text, $i, 1) =~ /[^\s;&|()<>]/) { $delim .= substr($text, $i, 1); $i++; }
                }
                if ($delim eq '') { $ERR = 'heredoc without a delimiter'; return; }
                $finish_word->();
                push @pending, { delim => $delim, strip => 1, body => '' };
                next;
            }
            if ($c eq '<' && substr($text, $i, 2) eq '<<') {
                $i += 2;
                while ($i < $n && substr($text, $i, 1) =~ /[ \t]/) { $i++; }
                my $q = substr($text, $i, 1);
                my $delim = '';
                if ($q eq "'" || $q eq '"') {
                    my $j = index($text, $q, $i + 1);
                    if ($j < 0) { $ERR = 'unterminated heredoc delimiter'; return; }
                    $delim = substr($text, $i + 1, $j - $i - 1);
                    $i = $j + 1;
                } else {
                    while ($i < $n && substr($text, $i, 1) =~ /[^\s;&|()<>]/) { $delim .= substr($text, $i, 1); $i++; }
                }
                if ($delim eq '') { $ERR = 'heredoc without a delimiter'; return; }
                $finish_word->();
                push @pending, { delim => $delim, strip => 0, body => '' };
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
            if (($c eq '&' || $c eq '|' || $c eq ';') && $i + 1 < $n && substr($text, $i + 1, 1) eq $c) { $i += 2; }
            else { $i++; }
            $flush->();
            next;
        }

        $add->($c); $i++;
    }
    $flush->();
}

scan($ARGV[0] // '');

if ($ERR) {
    print STDERR $MSG . " (release-gate could not parse this command: $ERR)\n";
    exit 2;
}
if ($WRITE) {
    print STDERR $MSG . "\n";
    exit 2;
}
exit 0;
PERL

if [[ "${rc}" -ne 0 ]]; then
  if [[ "${rc}" -ne 2 ]]; then
    echo "Blocked: release-gate could not evaluate this command. Re-run it as a plain command, or ask the release officer. (release-gate exit ${rc})" >&2
  fi
  exit 2
fi
exit 0
