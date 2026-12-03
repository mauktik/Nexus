#!/bin/sh
# SPDX-FileCopyrightText: 2026 Mauktik Gandhi
# SPDX-License-Identifier: Apache-2.0
# Live gate of nginx in Docker (nginx-docker-runtime WI 6.2, NFR-5). It runs
# the release tarball's nexusd, with providers.nginx.runtime: docker, against
# a real rootful Docker host whose official nginx image runs standalone as
# the container `nginx`, with restart policy `no` and the configuration
# bind-mounted (`-v /srv/nginx:/etc/nginx:ro`, includeDir /srv/nginx/conf.d).
# It drives the real `nexus` CLI and reads every result back without Nexus:
# `docker inspect`, `docker events`, the host's /proc, `sha256sum` and `ls`
# on the host, `docker exec nginx cat /proc/1/mountinfo`, and curl (or
# BusyBox wget) of a disposable site on a spare loopback port inside the
# container. It is POSIX sh, and BusyBox ash runs it.
#
# From a checkout, with the nexus CLI of the release:
#   sh test/live/nginx-docker-check.sh --ssh root@example.com
#                                    the run identity, the facts and the
#                                    plan; changes nothing, exits 0
#   NEXUS_TOKEN=... NEXUS_URL=https://example.com:7443 \
#     sh test/live/nginx-docker-check.sh --ssh root@example.com \
#     --release-sha256 <hex> --yes   the check
#   ... --yes --with-lifecycle       also stop, start and restart nginx
#   ... --yes --cleanup              undo what an interrupted run left
#
# The procedure, the page it fills and the rule for "passed" are in
# docs/verification/nginx-docker-live.md. Every command and its output go to
# the transcript (--transcript FILE), which ends with the page's "Run
# identity" and "Transcript" sections, filled. NEXUS_TOKEN is never written
# to it.
#
# What it touches: ONE disposable site, nexus-check-<random>.conf in the
# include directory, listening on 127.0.0.1 inside the container at a port
# nothing there listens on or names; its state in
# /var/lib/nexus-nginx-docker-check on the host. Nexus reloads nginx for that
# site only. It never edits nginx.conf or another site, and it compares a
# sha256 of every other file under the bind mount's host directory before
# and after. Stop, start and restart interrupt every site the container
# serves, so they run only with --with-lifecycle.

# Functions run through the EXIT trap, which shellcheck cannot follow.
# shellcheck disable=SC2317,SC2329
set -u
umask 022

PROG=nginx-docker-check.sh

# The token must not stay in any environment: not this process's (the
# kernel keeps the environment a process was started with, and every fork of
# it, such as a command substitution, shows that copy in /proc/<pid>/environ),
# and not a child's. So the script runs itself again, once, without
# NEXUS_TOKEN in its environment, and gets the token on file descriptor 3
# from a here-document. From then on the token is an unexported variable, and
# it reaches only `nexus host add` and the transcript check, both on stdin.
if [ -n "${NEXUS_TOKEN:-}" ] && [ -z "${NGINX_DOCKER_CHECK_TOKEN_FD:-}" ]; then
	if [ ! -r "$0" ]; then
		echo "$PROG: REFUSED: run it as a file (sh $PROG), not from stdin, so it can drop NEXUS_TOKEN from its environment" >&2
		exit 1
	fi
	unset CHECK_TOKEN
	CHECK_TOKEN=$NEXUS_TOKEN
	unset NEXUS_TOKEN
	NGINX_DOCKER_CHECK_TOKEN_FD=3
	export NGINX_DOCKER_CHECK_TOKEN_FD
	exec sh "$0" "$@" 3<<EOF
$CHECK_TOKEN
EOF
fi
unset CHECK_TOKEN
CHECK_TOKEN=
if [ "${NGINX_DOCKER_CHECK_TOKEN_FD:-}" = 3 ]; then
	unset NGINX_DOCKER_CHECK_TOKEN_FD
	IFS= read -r CHECK_TOKEN <&3 || CHECK_TOKEN=
	exec 3<&-
fi

H_STATE=${NGINX_DOCKER_CHECK_STATE:-/var/lib/nexus-nginx-docker-check}
case $H_STATE in /*/*) ;; *) echo "$PROG: NGINX_DOCKER_CHECK_STATE must be an absolute path below /" >&2; exit 2 ;; esac
case $H_STATE in *[!A-Za-z0-9_./-]* | */../* | */..) echo "$PROG: NGINX_DOCKER_CHECK_STATE holds a character outside A-Za-z0-9_./- or a '..'" >&2; exit 2 ;; esac
NEXUSD_BIN=/usr/local/bin/nexusd
CTR_NGINX=/usr/sbin/nginx
BLANK=______
# A space and a tab, for a bracket expression in grep and sed.
WS=$(printf ' \t')

# The expected readback of each NFR-5 item, fixed here. The page carries the
# same text (TC-102 checks it), and the verdict is pass only when the
# observed readback equals it. They and OBS1..OBS6 are read through eval.
# shellcheck disable=SC2034
{
EXP1='capability nginx enabled, initSystem docker; a bind mount covers includeDir; SecurityOptions without name=rootless or name=userns'
EXP2='stop: docker exited, Pid 0, Nexus stopped; start: docker running, Pid = Nexus mainPid, curl M1; restart: docker running, new Pid and StartedAt, Pid = Nexus mainPid, curl M1'
EXP3='verdict confirmed; masterPid = .State.Pid; workers replaced; .State.Pid, StartedAt and RestartCount unchanged; no kill event; curl M2; exe /usr/sbin/nginx; cmdline nginx: master process; pid namespace differs from the host init'
EXP4='Failed nginx-config-invalid; sha256sum = the pre-write sha256; curl M2; workers unchanged'
EXP5='valid whatIf: Succeeded, valid true; invalid whatIf: Succeeded, valid false; mountinfo unchanged; listing and sha256 under the bind directory unchanged'
EXP6='disable Succeeded; valid write Succeeded, sha256sum = sha256 of the sent text, not reloaded; invalid write Failed nginx-config-invalid, sha256sum unchanged; mountinfo unchanged'
OBS1=$BLANK OBS2=$BLANK OBS3=$BLANK OBS4=$BLANK OBS5=$BLANK OBS6=$BLANK
}

usage() {
	cat <<'EOF'
Usage: sh nginx-docker-check.sh [--yes] [--cleanup] [OPTIONS]

Without --yes it reads the run identity and the facts (the provider, the
container's mounts, a spare port) and prints the plan. It changes nothing
and exits 0.

Options:
  --yes                 run the check (adds, changes and finally removes the
                        disposable site; nexusd reloads nginx for it)
  --with-lifecycle      also stop, start and restart nginx through Nexus
                        (NFR-5 item 2). This interrupts every site the
                        container serves; off by default
  --cleanup             with --yes: remove what an interrupted run left (the
                        disposable site, the state), reload nginx inside the
                        container if the site was ever enabled, and start the
                        container if the run had stopped it
  --release-sha256 HEX  the published sha256 of the installed release's
                        nexusd binary, taken after its signature verified.
                        Required with --yes: the run stops at step 0 unless
                        the running binary has this sum
  --ssh TARGET          run the host commands over SSH (user@host), and the
                        nexus CLI here. TARGET must be root, or have sudo
                        without a password. Extra ssh options:
                        NEXUS_CHECK_SSH_OPTS
  --nexus-host NAME     use the host NAME already configured in your nexus
                        client (no NEXUS_TOKEN needed); otherwise the script
                        registers the host in a throwaway client config with
                        NEXUS_TOKEN
  --nexus PATH          the nexus CLI (default: nexus on PATH)
  --port N              the test site's port inside the container (default:
                        a random free one in 18100-18999)
  --transcript FILE     where to write the transcript (default:
                        ${TMPDIR:-/tmp}/nexus-live/nginx-docker-check-<host>-<UTC time>.txt,
                        outside any checkout: it names the real host). A
                        path inside a git work tree is refused unless git
                        ignores it

  -h, --help            this text

Environment:
  NEXUS_TOKEN  a token with nginx:read, nginx:write, nginx:config and
               nexusd:read (step 0's nexus nexusd get, which also needs
               providers.nexusd.enabled: true; the token is not needed
               with --nexus-host). Create it on the host, and revoke
               it afterwards:
                 nexusd token create --name nginx-docker-check --scope nginx:read --scope nginx:write --scope nginx:config --scope nexusd:read --expires 1d
                 nexusd token revoke nginx-docker-check
  NEXUS_URL    nexusd's URL, such as https://example.com:7443
               (default on the host: https:// and the first listen address in
               /etc/nexus/nexusd.yaml; required with --ssh unless
               --nexus-host is given). The certificate is pinned to
               `nexusd tls fingerprint`, read on the host. http:// is used
               only when set here.
  NEXUS_CHECK_SSH_OPTS  extra ssh options, word-split, such as "-p 2222"
  NGINX_DOCKER_CHECK_STATE  the state directory on the host (default
               /var/lib/nexus-nginx-docker-check); the buildsys tests set it.
               --cleanup removes only the files this script wrote there
               (state, state.new, snap.before, snap.after) and then the
               directory if that left it empty; it refuses a directory that
               holds anything else
  NGINX_DOCKER_CHECK_SNAP_MAX  the most entries the snapshot of the bind
               directory may hold (default 20000); a larger tree is refused

Exit status: 0 every NFR-5 item passed (and the plan-only run); 1 an item
or a check failed; 2 refused (a precondition failed, or step 0 stopped the
run); 3 nothing failed but an item did not run (item 2 without
--with-lifecycle).
EOF
}

YES=0
MODE=main
LIFECYCLE=0
SSH_TARGET=
NXHOST_GIVEN=
NEXUS_CLI=nexus
PORT=
TRANSCRIPT=
RELEASE_SUM=
ARGS="$*"
while [ $# -gt 0 ]; do
	case $1 in
	--yes) YES=1 ;;
	--with-lifecycle) LIFECYCLE=1 ;;
	--cleanup) MODE=cleanup ;;
	--ssh | --nexus-host | --nexus | --port | --transcript | --release-sha256)
		{ [ $# -ge 2 ] && [ -n "$2" ]; } || { echo "$PROG: $1 needs a value" >&2; exit 2; }
		case $1 in
		--ssh) SSH_TARGET=$2 ;;
		--nexus-host) NXHOST_GIVEN=$2 ;;
		--nexus) NEXUS_CLI=$2 ;;
		--port) PORT=$2 ;;
		--transcript) TRANSCRIPT=$2 ;;
		--release-sha256) RELEASE_SUM=$(printf '%s' "$2" | tr 'A-F' 'a-f') ;;
		esac
		shift
		;;
	-h | --help) usage; exit 0 ;;
	*) echo "$PROG: unknown argument: $1 (see --help)" >&2; exit 2 ;;
	esac
	shift
done
case $PORT in
'') ;;
*[!0-9]*) echo "$PROG: a port is a number: $PORT" >&2; exit 2 ;;
*) { [ "$PORT" -ge 1024 ] && [ "$PORT" -le 65535 ]; } || { echo "$PROG: port $PORT is not in 1024-65535" >&2; exit 2; } ;;
esac
case $NXHOST_GIVEN in *[!A-Za-z0-9._-]*) echo "$PROG: --nexus-host is a configured host name: letters, digits and ._-" >&2; exit 2 ;; esac

if [ -z "$TRANSCRIPT" ]; then
	_h=local
	[ -z "$SSH_TARGET" ] || _h=${SSH_TARGET#*@}
	_dir=${TMPDIR:-/tmp}/nexus-live
	# A shared /tmp lets another user create this name first, as a directory
	# they own: then they could rename the transcript away and put their own
	# file at its name. So the directory is made 0700 here, and an existing one
	# is trusted only when it is a real directory (not a symlink) that this
	# user owns (test -O) and that neither the group nor others can write.
	(umask 077; mkdir -m 700 "$_dir") 2>/dev/null || [ -d "$_dir" ] || { echo "$PROG: cannot create $_dir for the transcript; pass --transcript" >&2; exit 2; }
	_ls=$(ls -ldn "$_dir" 2>/dev/null)
	case $_ls in
	d????[!w]??[!w]*) _wr= ;;
	*) _wr=1 ;;
	esac
	if [ -L "$_dir" ] || [ ! -O "$_dir" ] || [ -n "$_wr" ]; then
		echo "$PROG: $_dir is not a real directory owned by you and closed to group and others (ls: $_ls): another user may have made it. Remove it, or pass --transcript" >&2
		exit 2
	fi
	TRANSCRIPT=$_dir/nginx-docker-check-$_h-$(date -u +%Y%m%dT%H%M%SZ).txt
fi
# The raw transcript names the real host, NEXUS_URL and paths, and this
# repository is public: refuse a transcript inside a git work tree unless git
# ignores that name. (git -C moves into the directory first, so it is given
# the name alone: a relative path would be resolved twice.)
_tdir=$(dirname "$TRANSCRIPT")
if [ "$(git -C "$_tdir" rev-parse --is-inside-work-tree 2>/dev/null)" = true ] &&
	! git -C "$_tdir" check-ignore -q -- "$(basename "$TRANSCRIPT")" 2>/dev/null; then
	echo "$PROG: the transcript $TRANSCRIPT is inside a git work tree and not ignored: it holds real host names and paths. Write it outside the checkout (the default), or under a name .gitignore covers" >&2
	exit 2
fi
# Create the transcript exclusively and private: a name that already exists,
# including a symlink planted at it, is refused rather than appended to, and
# the file is 0600 because it records the host's files and processes.
if [ -e "$TRANSCRIPT" ] || [ -L "$TRANSCRIPT" ]; then
	echo "$PROG: the transcript $TRANSCRIPT already exists; choose another --transcript or remove it" >&2
	exit 2
fi
if ! (umask 077; set -C; : >"$TRANSCRIPT") 2>/dev/null; then
	echo "$PROG: cannot create the transcript $TRANSCRIPT" >&2
	exit 2
fi
# Open it once, on descriptor 4, and append through that descriptor only
# (tee -a /dev/fd/4): a name swapped for another file or a symlink after this
# point cannot redirect the transcript. A file that is not the empty one
# created above (owned by this user) is refused.
TOUT=/dev/fd/4
exec 4>>"$TRANSCRIPT"
if [ ! -O "$TOUT" ] || [ -s "$TOUT" ]; then
	echo "$PROG: the transcript $TRANSCRIPT is not the empty file this run created: it was replaced while it was being opened" >&2
	exit 2
fi
TMPD=$(mktemp -d "${TMPDIR:-/tmp}/nginx-docker-check.XXXXXX") || { echo "$PROG: mktemp failed" >&2; exit 2; }
REPO=$(cd "$(dirname "$0")" && pwd)

FAILS=0
INCONCL=0
RESULTS=
CHANGED=0 # the host holds something of this run, so an exit must undo it
CLEANED=0
HSUDO=0
HXT=
NXHOST=
CTR=nginx
INCDIR=
SUFFIX=.conf
DSUFFIX=.disabled
ROOTDIR=
CINCDIR=
SITE=
SITE_W=
SITE_EXTRA=
RAND=
ENABLED_EVER=0
STOPPED_BY_US=0
INFLIGHT=
FETCH=
PROVIDER_OK=0
SITE_OK=0
KERNEL_OK=0
ID_FAIL=
ID_VERSION=$BLANK ID_COMMIT=$BLANK ID_INSTALLED=$BLANK ID_RELEASE=$BLANK
ID_KERNEL=$BLANK ID_ENGINE=$BLANK ID_DIGEST=$BLANK

# --- transcript ----------------------------------------------------------

log() { printf '%s\n' "$*" | tee -a "$TOUT"; }
note() { log "[$(date -u +%H:%M:%S)] $*"; }

# shown ARG...: the arguments as a shell would need them typed.
shown() {
	_sh=
	for _a in "$@"; do
		case $_a in
		'' | *[!A-Za-z0-9_./:=@%+,-]*) _a="'$(printf '%s' "$_a" | sed "s/'/'\\\\''/g")'" ;;
		esac
		_sh="$_sh${_sh:+ }$_a"
	done
	printf '%s' "$_sh"
}

# one TEXT: TEXT on one line, at most 240 characters, for an observed value.
one() { printf '%s' "$1" | tr '\n\r\t' '   ' | cut -c1-240; }

# Values that reach host shell commands come from nexusd's answer, Docker,
# the host or the state file. None is trusted: each must match a strict
# allowlist, or the script refuses, and each is also quoted (shown) where it
# is used.
valid_ctr() { case $1 in '' | [!A-Za-z0-9]* | *[!A-Za-z0-9_.-]*) return 1 ;; esac; }
valid_suffix() {
	case $1 in .*) ;; *) return 1 ;; esac
	case ${1#.} in '' | *[!a-z0-9.]*) return 1 ;; esac
}
valid_path() {
	case $1 in /*) ;; *) return 1 ;; esac
	case $1 in *[!A-Za-z0-9_./@+-]* | */../* | */..) return 1 ;; esac
}
valid_site() { case $1 in nexus-check-[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]) ;; *) return 1 ;; esac; }
valid_num() { case $1 in '' | *[!0-9]*) return 1 ;; esac; }
valid_hex() { printf '%s\n' "$2" | grep -Eqx "[0-9a-f]{$1}"; }
# A release tag: v<major>.<minor>.<patch>, with an optional -rc<n>, and no
# git describe (-<n>-g<hash>), -dirty or dev form.
is_release_tag() { printf '%s\n' "$1" | grep -Eqx 'v[0-9]+\.[0-9]+\.[0-9]+(-rc[0-9]+)?'; }

# check_values SOURCE: refuse unless the include directory, the suffixes and
# the container name (from SOURCE) are what the allowlists permit.
check_values() {
	valid_path "$INCDIR" || refuse "$1 gave an include directory that is not an absolute path of letters, digits and _./@+- without '..': $(shown "$INCDIR")"
	valid_suffix "$SUFFIX" || refuse "$1 gave an include suffix that is not a dot and then lowercase letters, digits or dots: $(shown "$SUFFIX")"
	valid_suffix "$DSUFFIX" || refuse "$1 gave a disabled suffix that is not a dot and then lowercase letters, digits or dots: $(shown "$DSUFFIX")"
	valid_ctr "$CTR" || refuse "$1 gave a container name outside [A-Za-z0-9][A-Za-z0-9_.-]*: $(shown "$CTR")"
}

# result ID STATUS DETAIL: STATUS is PASS, FAIL, NOT-RUN or INFO.
result() {
	RESULTS="$RESULTS
$1|$2|$3"
	log "RESULT $1: $2 - $3"
	case $2 in
	FAIL) FAILS=$((FAILS + 1)) ;;
	NOT-RUN) INCONCL=$((INCONCL + 1)) ;;
	esac
}

# item N OBSERVED: record NFR-5 item N's observed readback, and its verdict:
# pass only when it equals the expected text.
item() {
	eval "OBS$1=\$2"
	eval "_e=\$EXP$1"
	if [ "$2" = "$_e" ]; then
		result "item-$1" PASS "$2"
	else
		result "item-$1" FAIL "observed: $2 | expected: $_e"
	fi
}

refuse() {
	log "REFUSED: $*"
	exit 2
}

sha_stdin() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum | cut -d' ' -f1
	else
		shasum -a 256 | cut -d' ' -f1
	fi
}
sha_text() { printf '%s' "$1" | sha_stdin; } # the SHA-256 of the text $1, exactly as given

rand_hex8() { od -An -N4 -tx1 /dev/urandom | tr -d ' \n'; }
rand_port() { echo $((18100 + $(od -An -N2 -tu2 /dev/urandom | tr -d ' \n') % 900)); }

# --- the host: local, or over SSH ----------------------------------------

ssh_() {
	# shellcheck disable=SC2086 # NEXUS_CHECK_SSH_OPTS is word-split on purpose.
	ssh -o BatchMode=yes -o LogLevel=ERROR ${NEXUS_CHECK_SSH_OPTS:-} -o ConnectTimeout=15 -o ServerAliveInterval=10 -o ServerAliveCountMax=3 "$SSH_TARGET" "$@"
}

# hx CMD: run the shell command CMD as root on the host, unlogged. HX_OUT
# holds its output (stdout and stderr), HX_RC its status. hx_in does the
# same with this script's stdin as the command's: redirect it from a file,
# never pipe into it, or HX_OUT and HX_RC are set in a subshell and lost.
hx() { hx_in "$1" </dev/null; }
hx_in() {
	# HXT bounds each host command (a hung dockerd or docker exec must not
	# block the cleanup); it is empty where the host has no timeout.
	# shellcheck disable=SC2086 # HXT is "timeout N" or empty: word-split on purpose.
	if [ -z "$SSH_TARGET" ]; then
		HX_OUT=$($HXT sh -c "$1" 2>&1)
	elif [ "$HSUDO" = 1 ]; then
		HX_OUT=$(ssh_ "sudo -n ${HXT:+$HXT }sh -c $(shown "$1")" 2>&1)
	else
		HX_OUT=$(ssh_ "${HXT:+$HXT }sh -c $(shown "$1")" 2>&1)
	fi
	HX_RC=$?
}

# hrun CMD: hx, logged as "$ [host] CMD" with the output and a non-zero exit.
hrun() {
	log "\$ [host] $1"
	hx "$1"
	[ -z "$HX_OUT" ] || printf '%s\n' "$HX_OUT" | tee -a "$TOUT"
	[ "$HX_RC" -eq 0 ] || log "(exit $HX_RC)"
	return "$HX_RC"
}

# host_root: the host commands run as root (directly, or with sudo -n). The
# plan-only run warns instead of refusing.
host_root() {
	if [ -z "$SSH_TARGET" ]; then
		[ "$(id -u)" = 0 ] && return
		[ "$YES" = 1 ] || { log "WARNING: not root: the plan's host reads may fail, and --yes refuses (run as root on the host, or use --ssh)"; return; }
		refuse "run this as root on the host, or from another machine with --ssh"
	fi
	hx 'id -u'
	if [ "$HX_RC" -ne 0 ]; then
		log "$HX_OUT"
		refuse "ssh $SSH_TARGET failed (exit $HX_RC); it must log in without a password prompt (BatchMode)"
	fi
	if [ "$HX_OUT" != 0 ]; then
		HSUDO=1
		hx 'id -u'
		{ [ "$HX_RC" -eq 0 ] && [ "$HX_OUT" = 0 ]; } ||
			refuse "$SSH_TARGET is not root and sudo -n does not work there: use root@host, or allow sudo without a password"
	fi
}

# host_timeout: HXT, "timeout 300" when the host has timeout, so no host
# command can hang the run or its cleanup for longer than 5 minutes.
host_timeout() {
	HXT=
	# Run it, not just find it: a BusyBox before 1.30 has `timeout -t N`, and
	# "timeout 300" there fails every host command (CR-25).
	hx 'timeout 300 true >/dev/null 2>&1'
	if [ "$HX_RC" -eq 0 ]; then
		HXT='timeout 300'
	else
		echo "$PROG: warning: the host's timeout does not take a plain duration: its commands are not time-bounded" >&2
	fi
}

host_in_container() {
	hx '[ -e /.dockerenv ] || [ -e /run/.containerenv ] || grep -qa container= /proc/1/environ'
	[ "$HX_RC" -eq 0 ]
}

# --- host state (/var/lib/nexus-nginx-docker-check/state) ----------------

# The state names the nexus host only when it is one of the operator's own
# (--nexus-host): the throwaway client config of a token run is gone after
# the run, and --cleanup registers its own.
save_state() {
	printf 'site=%s\nport=%s\nincdir=%s\nsuffix=%s\ndsuffix=%s\nctr=%s\nrootdir=%s\nenabled_ever=%s\nstopped_by_us=%s\nlifecycle=%s\ninflight=%s\nnxhost=%s\n' \
		"$SITE" "$PORT" "$INCDIR" "$SUFFIX" "$DSUFFIX" "$CTR" "$ROOTDIR" "$ENABLED_EVER" "$STOPPED_BY_US" "$LIFECYCLE" "$INFLIGHT" "$NXHOST_GIVEN" >"$TMPD/state"
	hx_in "umask 077 && mkdir -p $H_STATE && cat >$H_STATE/state.new && mv -f $H_STATE/state.new $H_STATE/state" <"$TMPD/state"
	[ "$HX_RC" -eq 0 ] || { log "WARNING: could not write $H_STATE/state: $HX_OUT"; return 1; }
}

state_value() { printf '%s\n' "$STATE_TEXT" | sed -n "s/^$1=//p" | head -n 1; }

load_state() {
	hx "cat $H_STATE/state"
	[ "$HX_RC" -eq 0 ] || return 1
	STATE_TEXT=$HX_OUT
	SITE=$(state_value site) PORT=$(state_value port) INCDIR=$(state_value incdir)
	CTR=$(state_value ctr) ROOTDIR=$(state_value rootdir)
	_v=$(state_value suffix)
	[ -z "$_v" ] || SUFFIX=$_v
	_v=$(state_value dsuffix)
	[ -z "$_v" ] || DSUFFIX=$_v
	ENABLED_EVER=$(state_value enabled_ever) STOPPED_BY_US=$(state_value stopped_by_us)
	[ "$(state_value lifecycle)" != 1 ] || LIFECYCLE=1
	INFLIGHT=$(state_value inflight)
	[ -n "$NXHOST_GIVEN" ] || NXHOST_GIVEN=$(state_value nxhost)
	valid_site "$SITE" || refuse "$H_STATE/state names the site $(shown "$SITE"), not nexus-check- and 8 hex digits: look at it and remove what is left by hand"
	SITE_W=$SITE-w
	check_values "$H_STATE/state"
	[ -z "$ROOTDIR" ] || valid_path "$ROOTDIR" || refuse "$H_STATE/state has an unexpected bind directory: $(shown "$ROOTDIR")"
	[ -z "$PORT" ] || valid_num "$PORT" || refuse "$H_STATE/state has a port that is not a number: $(shown "$PORT")"
	case $INFLIGHT in '' | *[!0-9a-f-]*) [ -z "$INFLIGHT" ] || refuse "$H_STATE/state has an unexpected operation ID: $(shown "$INFLIGHT")" ;; esac
	case $NXHOST_GIVEN in *[!A-Za-z0-9._-]*) refuse "$H_STATE/state has an unexpected nexus host name: $(shown "$NXHOST_GIVEN")" ;; esac
}

# --- the container, from the host -----------------------------------------

# dk_state: D_STATUS, D_PID, D_STARTED and D_RESTARTS from docker inspect.
dk_state() {
	hrun "docker inspect -f '{{.State.Status}} {{.State.Pid}} {{.State.StartedAt}} {{.RestartCount}}' $(shown "$CTR")"
	D_STATUS='' D_PID='' D_STARTED='' D_RESTARTS=''
	[ "$HX_RC" -eq 0 ] || return 1
	# shellcheck disable=SC2086 # Four words.
	set -- $HX_OUT
	D_STATUS=${1:-} D_PID=${2:-} D_STARTED=${3:-} D_RESTARTS=${4:-}
	valid_num "$D_PID" || D_PID=
}

# workers_of PID: WORKERS, the sorted children of PID in the host's /proc
# titled exactly "nginx: worker process".
workers_of() {
	WORKERS=
	valid_num "$1" || return 1
	# shellcheck disable=SC2016 # Expanded on the host.
	hx 'm='"$1"'; w=; for d in /proc/[0-9]*; do s=$(cat $d/stat 2>/dev/null) || continue; s=${s##*") "}; set -- $s; [ "$2" = "$m" ] || continue; case $(tr "\0" " " 2>/dev/null <$d/cmdline | sed "s/ *\$//") in "nginx: worker process") w="$w ${d#/proc/}" ;; esac; done; echo $w | tr " " "\n" | sort -n | tr "\n" " "'
	WORKERS=$(printf '%s' "$HX_OUT" | sed 's/ *$//')
}

show_workers() {
	workers_of "$1"
	log "  (host /proc) children of $1 titled \"nginx: worker process\": ${WORKERS:-none}"
}

# wait_reload MASTER OLD SECONDS: until no worker of OLD is still an active
# worker of MASTER and there is a new one. 1 when SECONDS pass first, the
# master has no worker at all, or OLD is empty (nothing to wait for is not a
# reload applied).
wait_reload() {
	[ -n "$2" ] || return 1
	_wr=$(($(date +%s) + $3))
	while :; do
		workers_of "$1" || return 1
		[ -n "$WORKERS" ] || return 1
		_left=
		for _o in $2; do
			case " $WORKERS " in *" $_o "*) _left="$_left $_o" ;; esac
		done
		[ -n "$_left" ] || return 0
		[ "$(date +%s)" -lt "$_wr" ] || return 1
		sleep 0.2
	done
}

# fetch_tool: FETCH, curl or wget inside the container.
fetch_tool() {
	hx "docker exec $(shown "$CTR") curl --version"
	if [ "$HX_RC" -eq 0 ]; then
		FETCH=curl
		return
	fi
	hx "docker exec $(shown "$CTR") wget --help"
	case $HX_OUT in *[Uu]sage*) FETCH=wget ;; *) refuse "neither curl nor wget runs in container $CTR: the readback of the test port needs one" ;; esac
}

# fetch: FETCH_BODY and FETCH_STATE (served, refused or error) of
# http://127.0.0.1:PORT/ inside the container.
fetch() {
	FETCH_BODY='' FETCH_STATE=error
	if [ "$FETCH" = wget ]; then
		hrun "docker exec $(shown "$CTR") wget -q -T 5 -O - http://127.0.0.1:$PORT/"
	else
		hrun "docker exec $(shown "$CTR") curl -sS -m 5 http://127.0.0.1:$PORT/"
	fi
	FETCH_BODY=$HX_OUT
	if [ "$HX_RC" -eq 0 ]; then
		FETCH_STATE=served
	elif [ "$FETCH" != wget ] && [ "$HX_RC" -eq 7 ]; then
		FETCH_STATE=refused
	else
		case $HX_OUT in *[Rr]efused*) FETCH_STATE=refused ;; *) FETCH_STATE="error(exit $HX_RC)" ;; esac
	fi
}

# curl_piece MARK: "curl MARK" when the port serves MARK, else what it did.
curl_piece() {
	if [ "$FETCH_STATE" = served ] && [ "$FETCH_BODY" = "$(marker "$1")" ]; then
		printf 'curl %s' "$1"
	else
		printf 'curl %s %s' "$FETCH_STATE" "$(one "'$FETCH_BODY'")"
	fi
}

# site_sha FILE: SHA, the sha256 of FILE in the include directory on the
# host, or "absent"; logged with ls -ln.
site_sha() {
	hrun "cd $(shown "$INCDIR") && ls -ln -- $(shown "$1") && sha256sum -- $(shown "$1")"
	SHA=absent
	[ "$HX_RC" -eq 0 ] || return 0
	SHA=$(printf '%s\n' "$HX_OUT" | grep "  $1\$" | cut -d' ' -f1)
	[ -n "$SHA" ] || SHA=absent
}

# mountinfo: MI, the sha256 of the container's PID 1 mountinfo, read with
# docker exec cat (the lines are logged once).
mountinfo() {
	hx "docker exec $(shown "$CTR") cat /proc/1/mountinfo"
	if [ "$HX_RC" -ne 0 ]; then
		log "\$ [host] docker exec $(shown "$CTR") cat /proc/1/mountinfo"
		log "$HX_OUT"
		MI="unreadable(exit $HX_RC)"
		return 1
	fi
	MI=$(printf '%s\n' "$HX_OUT" | sha_stdin)
	log "  docker exec $CTR cat /proc/1/mountinfo: $(printf '%s\n' "$HX_OUT" | grep -c .) lines, sha256 $MI"
}

# snap_cmd ROOT [EXCLUDE]: one line per entry under ROOT, leaving out the
# files of the site EXCLUDE (and of EXCLUDE-w): type, mode, uid, gid, and
# for a file its size, mtime and sha256; a symlink's target. Its status is
# not 0 when find could not list ROOT (it was once lost to /dev/null, so two
# empty snapshots compared equal).
snap_cmd() {
	# shellcheck disable=SC2016 # Expanded on the host.
	printf '%s' 'X='"${2:-}"'; L=$(mktemp) && { if find '"$(shown "$1")"' -print >"$L" 2>/dev/null; then sort "$L" | while IFS= read -r f; do b=${f##*/}; if [ -n "$X" ]; then case $b in "$X".* | ."$X".* | "$X"-w.* | ."$X"-w.*) continue ;; esac; fi; if [ -L "$f" ]; then echo "L $(stat -c "%a %u %g" "$f") $f -> $(readlink "$f")"; elif [ -f "$f" ]; then echo "F $(stat -c "%a %u %g %s %Y" "$f") $(sha256sum <"$f" | cut -d" " -f1) $f"; elif [ -d "$f" ]; then echo "D $(stat -c "%a %u %g" "$f") $f"; else echo "O $(stat -c "%a %u %g" "$f") $f"; fi; done; else false; fi; r=$?; rm -f "$L"; [ "$r" -eq 0 ]; }'
}

# snap_count ROOT: the number of entries under ROOT, at most SNAP_MAX + 1;
# the snapshot hashes every file, so a huge tree is refused, not waited for.
SNAP_MAX=${NGINX_DOCKER_CHECK_SNAP_MAX:-20000}
snap_count() {
	hx "find $(shown "$1") -print 2>/dev/null | head -n $((SNAP_MAX + 1)) | wc -l"
	SNAP_N=$(printf '%s' "$HX_OUT" | tr -d ' \n')
}

# mounts: ROOTDIR, the host directory of the container's bind mount that
# covers INCDIR (the longest such directory), and CINCDIR, INCDIR inside the
# container. COVER is the mount, empty when none covers.
mounts() {
	COVER='' ROOTDIR='' CINCDIR=''
	hrun "docker inspect -f '{{range .Mounts}}{{println .Type .Source .Destination}}{{end}}' $(shown "$CTR")"
	[ "$HX_RC" -eq 0 ] || return 1
	[ -n "$INCDIR" ] || return 1
	_best=
	while read -r _t _s _d; do
		[ "$_t" = bind ] || continue
		{ valid_path "$_s" && valid_path "$_d"; } || continue
		case $INCDIR in
		"$_s" | "$_s"/*) ;;
		*) [ "$_s" = / ] || continue ;;
		esac
		[ "${#_s}" -gt "${#_best}" ] || [ -z "$_best" ] || continue
		_best=$_s COVER="$_s -> $_d"
		_rest=${INCDIR#"$_s"}
		[ "$_s" != / ] || _rest=$INCDIR
		CINCDIR=${_d%/}$_rest
	done <<EOF
$HX_OUT
EOF
	[ -n "$_best" ] || return 1
	ROOTDIR=$_best
	# The whole host root is too much to hash; the include directory is
	# what Nexus writes.
	[ "$ROOTDIR" != / ] || ROOTDIR=$INCDIR
	log "  the bind $COVER covers includeDir $INCDIR at $CINCDIR in container $CTR"
}

# port_free P: nothing in the container listens on P (/proc/net/tcp and
# tcp6, read with docker exec cat), and no file under ROOTDIR names it in a
# listen directive.
port_free() {
	_hex=$(printf '%04X' "$1")
	hx "docker exec $(shown "$CTR") cat /proc/net/tcp /proc/net/tcp6"
	[ "$HX_RC" -eq 0 ] || return 2
	printf '%s\n' "$HX_OUT" | awk -v p="$_hex" '$4 == "0A" { n = split($2, a, ":"); if (a[n] == p) f = 1 } END { exit !f }' && return 1
	hx "grep -rsEn 'listen[$WS]([^;]*[^0-9])?$1([^0-9]|\$)' $(shown "$ROOTDIR")"
	[ "$HX_RC" -ne 0 ]
}

pick_port() {
	if [ -n "$PORT" ]; then
		port_free "$PORT"
		case $? in
		0) ;;
		2) refuse "cannot read the listening sockets in container $CTR (docker exec cat /proc/net/tcp): is it running?" ;;
		*) refuse "port $PORT is in use in container $CTR, or named by a listen directive under $ROOTDIR" ;;
		esac
	else
		_i=0
		while :; do
			PORT=$(rand_port)
			port_free "$PORT"
			case $? in
			0) break ;;
			2) PORT=; return 1 ;;
			esac
			_i=$((_i + 1))
			[ "$_i" -lt 30 ] || refuse "found no free port in 18100-18999; pass --port"
		done
	fi
	log "  port $PORT: nothing in container $CTR listens on it (docker exec cat /proc/net/tcp /proc/net/tcp6), and no listen directive under $ROOTDIR names it"
}

# --- the nexus CLI -------------------------------------------------------

# with_timeout SECONDS CMD...: CMD, killed with SIGTERM after SECONDS.
with_timeout() {
	_wt=$1
	shift
	"$@" &
	_wp=$!
	(
		_i=0
		while [ "$_i" -lt "$_wt" ]; do
			sleep 1
			kill -0 "$_wp" 2>/dev/null || exit 0
			_i=$((_i + 1))
		done
		kill "$_wp"
	) >/dev/null 2>&1 &
	wait "$_wp"
}

# nx ARG...: the nexus CLI against the host, logged, bounded by NX_TIMEOUT
# seconds. NX_OUT is stdout, NX_ERR stderr, NX_RC the status.
NX_TIMEOUT=60
nx() {
	log "\$ $(shown nexus --host "$NXHOST" "$@")"
	NX_OUT=$(with_timeout "$NX_TIMEOUT" "$NEXUS_CLI" --host "$NXHOST" "$@" 2>"$TMPD/nxerr")
	NX_RC=$?
	NX_ERR=$(cat "$TMPD/nxerr")
	[ -z "$NX_OUT" ] || printf '%s\n' "$NX_OUT" | tee -a "$TOUT"
	[ -z "$NX_ERR" ] || printf '%s\n' "$NX_ERR" | sed 's/^/(stderr) /' | tee -a "$TOUT"
	[ "$NX_RC" -eq 0 ] || log "(exit $NX_RC)"
	return "$NX_RC"
}

json_str() { printf '%s' "$2" | grep -o "\"$1\":\"[^\"]*\"" | head -n 1 | cut -d'"' -f4; }
json_num() { printf '%s' "$2" | grep -oE "\"$1\":-?[0-9]+" | head -n 1 | cut -d: -f2; }
json_bool() { printf '%s' "$2" | grep -oE "\"$1\":(true|false)" | head -n 1 | cut -d: -f2; }
op_problem() { printf '%s' "$1" | grep -o 'urn:nexus:problem:[a-z-]*' | head -n 1 | sed 's/.*://'; }

# setup_client: NXHOST, the host the CLI targets. With --nexus-host, the
# operator's own client config; otherwise a throwaway one in TMPD, with the
# certificate pinned to what `nexusd tls fingerprint` prints on the host and
# NEXUS_TOKEN passed on stdin (never in an argument or the transcript).
setup_client() {
	command -v "$NEXUS_CLI" >/dev/null 2>&1 || refuse "the nexus CLI ($NEXUS_CLI) is not found: install it from the release (nexus-<version>-<os>-<arch>.tar.gz), or pass --nexus PATH"
	if [ -n "$NXHOST_GIVEN" ]; then
		NXHOST=$NXHOST_GIVEN
		note "nexus CLI: the configured host $NXHOST (your client config)"
		return
	fi
	[ -n "$CHECK_TOKEN" ] || return 1
	_url=${NEXUS_URL:-}
	if [ -z "$_url" ]; then
		[ -z "$SSH_TARGET" ] || refuse "with --ssh, set NEXUS_URL (such as https://example.com:7443) or pass --nexus-host"
		hx "sed -n 's/^listen:[$WS]*.[$WS]*\"\\([^\"]*\\)\".*/\\1/p' /etc/nexus/nexusd.yaml | head -n 1"
		_addr=${HX_OUT:-127.0.0.1:7443}
		_port=${_addr##*:} _host=${_addr%:*}
		case $_host in 0.0.0.0 | '' | '[::]') _host=127.0.0.1 ;; esac
		_url=https://$_host:$_port
	fi
	case $_url in
	https://*) ;;
	http://*) log "WARNING: NEXUS_URL is plain http, as you set it: nexusd is not authenticated and the token crosses unencrypted. Every value nexusd returns is still checked against an allowlist." ;;
	*) refuse "NEXUS_URL must start with https:// (or http://, set on purpose): $(shown "$_url")" ;;
	esac
	export XDG_CONFIG_HOME="$TMPD/xdg"
	mkdir -p "$XDG_CONFIG_HOME" && chmod 0700 "$XDG_CONFIG_HOME"
	NXHOST=nginx-docker-check
	case $_url in
	https://*)
		hrun "$NEXUSD_BIN tls fingerprint" || refuse "could not read nexusd's certificate fingerprint on the host"
		_fp=$HX_OUT
		log "\$ (the token, on stdin) | $(shown nexus host add "$NXHOST" --url "$_url" --fingerprint "$_fp" --token-stdin)"
		printf '%s\n' "$CHECK_TOKEN" | "$NEXUS_CLI" host add "$NXHOST" --url "$_url" --fingerprint "$_fp" --token-stdin >"$TMPD/hostadd" 2>&1
		;;
	*)
		log "\$ (the token, on stdin) | $(shown nexus host add "$NXHOST" --url "$_url" --token-stdin)"
		printf '%s\n' "$CHECK_TOKEN" | "$NEXUS_CLI" host add "$NXHOST" --url "$_url" --token-stdin >"$TMPD/hostadd" 2>&1
		;;
	esac
	_rc=$?
	sed 's#[^ ]*/xdg/nexus/config.yaml#<throwaway client config>#' "$TMPD/hostadd" | tee -a "$TOUT"
	[ "$_rc" -eq 0 ] || refuse "nexus host add failed (exit $_rc)"
}

# op ARG...: submit an nginx operation with --no-wait, record it in the host
# state while it runs, and wait for its end. OP, OPJ (the operation's JSON
# line), OPS (its status) and OPP (its problem). 1 when no operation was
# created (refused before it existed).
op() {
	OP='' OPJ='' OPS='' OPP=''
	nx "$@" --no-wait -o jsonl
	OP=$(json_str id "$(printf '%s\n' "$NX_OUT" | head -n 1)")
	case $OP in *[!0-9a-f-]*) OP= ;; esac
	if [ -z "$OP" ]; then
		OPP=$(op_problem "$NX_OUT $NX_ERR")
		OPS=refused
		return 1
	fi
	INFLIGHT=$OP
	save_state
	op_wait "$OP" 300
	INFLIGHT=
	save_state
}

# op_wait ID SECONDS: poll the operation until it ends; log it once at the end.
op_wait() {
	_owend=$(($(date +%s) + $2))
	while :; do
		OPJ=$(with_timeout 20 "$NEXUS_CLI" --host "$NXHOST" operation get "$1" -o jsonl 2>/dev/null | head -n 1)
		OPS=$(json_str status "$OPJ")
		case $OPS in Succeeded | Failed | Canceled) break ;; esac
		if [ "$(date +%s)" -ge "$_owend" ]; then
			note "operation $1 has not ended after $2 s (status ${OPS:-?})"
			break
		fi
		sleep 1
	done
	log "\$ $(shown nexus --host "$NXHOST" operation get "$1" -o jsonl)"
	log "$OPJ"
	OPP=$(op_problem "$OPJ")
	note "operation $1: $OPS${OPP:+ $OPP}"
}

# --- the disposable site's contents ---------------------------------------

# content MARK [NAME]: a server on 127.0.0.1:PORT that answers
# "nexus-check RAND MARK".
content() {
	printf 'server {\n    listen 127.0.0.1:%s;\n    server_name %s.invalid;\n    default_type text/plain;\n    location / { return 200 "nexus-check %s %s\\n"; }\n}\n' \
		"$PORT" "${2:-$SITE}" "$RAND" "$1"
}
marker() { echo "nexus-check $RAND $1"; }
BAD_CONTENT='nexus_check_unknown_directive on;
'

# --- facts, step 0 and the plan --------------------------------------------

header() {
	log "# $PROG transcript: nginx-docker-runtime WI 6.2, the NFR-5 live gate"
	log "# started $(date -u +%Y-%m-%dT%H:%M:%SZ), mode $MODE, host ${SSH_TARGET:-this machine}, arguments: ${ARGS:-(none)}"
	log "# script sha256 $(sha_stdin <"$0")"
	host_in_container && IN_CONTAINER=1 || IN_CONTAINER=0
	if [ "$IN_CONTAINER" = 1 ]; then
		log "# CONTAINER DETECTED on the host (/.dockerenv, /run/.containerenv or container= in PID 1's environment):"
		log "# this transcript is a dry run, NOT real-host evidence."
	fi
}

# provider: the container name, include directory and suffixes from
# `nexus nginx get`, each checked against its allowlist.
provider() {
	PROVIDER_OK=0
	if [ -z "$NXHOST" ]; then
		log "(no NEXUS_TOKEN and no --nexus-host: the provider was not asked; assuming container $CTR)"
		return 1
	fi
	nx nginx get -o jsonl
	_init=$(json_str initSystem "$NX_OUT") _st=$(json_str state "$NX_OUT")
	INCDIR=$(json_str includeDir "$NX_OUT")
	CTR=$(json_str service "$NX_OUT")
	_v=$(json_str includeSuffix "$NX_OUT")
	[ -z "$_v" ] || SUFFIX=$_v
	_v=$(json_str disabledSuffix "$NX_OUT")
	[ -z "$_v" ] || DSUFFIX=$_v
	{ [ "$NX_RC" -eq 0 ] && [ -n "$INCDIR" ]; } || refuse "nexus nginx get failed: is the nginx provider enabled with runtime: docker, and does the token have nginx:read?"
	check_values "nexus nginx get"
	if [ "$_init" = docker ] && [ "$_st" = running ]; then
		PROVIDER_OK=1
		log "  provider: initSystem docker, container $CTR running, includeDir $INCDIR"
	else
		log "  provider: initSystem $_init, state $_st (this check needs runtime: docker and the container running)"
	fi
}

# id_fail REASON: a step 0 readback failed; the run stops before step 1.
id_fail() {
	ID_FAIL="$ID_FAIL${ID_FAIL:+; }$*"
	log "  step 0: $*"
}

# kernel_ge MAJOR MINOR: the kernel release is at least MAJOR.MINOR.
kernel_ge() {
	_kmaj=${ID_KERNEL%%.*}
	_krest=${ID_KERNEL#*.}
	_kmin=${_krest%%[!0-9]*}
	{ valid_num "$_kmaj" && valid_num "$_kmin"; } || return 1
	[ "$_kmaj" -gt "$1" ] || { [ "$_kmaj" -eq "$1" ] && [ "$_kmin" -ge "$2" ]; }
}

# identity: step 0 (TC-L0). Every "Run identity" value, read back before any
# step; ID_FAIL says why the run must stop before step 1.
identity() {
	log ""
	note "== Step 0: the run identity (TC-L0)"
	ID_FAIL=
	if [ -n "$NXHOST" ]; then
		nx nexusd get -o jsonl
		# The CLI sorts the keys: previous.version, the rollback binary's,
		# comes before the daemon's own, so the previous object goes first.
		_v=$(json_str version "$(printf '%s' "$NX_OUT" | sed 's/.*"properties":{/{/; s/"previous":{[^}]*}//')")
		[ -z "$_v" ] || ID_VERSION=$_v
	fi
	if [ "$ID_VERSION" = "$BLANK" ]; then
		id_fail "nexus nexusd get gave no version (it needs providers.nexusd.enabled: true on the host, and nexusd:read in the token)"
	elif ! is_release_tag "$ID_VERSION"; then
		id_fail "nexusd version $(shown "$ID_VERSION") is not exactly a release tag (v<major>.<minor>.<patch>[-rc<n>]); a git describe, -dirty or dev build names no single commit"
	else
		log "\$ (this checkout) git rev-parse --verify --quiet $ID_VERSION^{commit}"
		_c=$(cd "$REPO" && git rev-parse --verify --quiet "$ID_VERSION^{commit}" 2>&1)
		log "${_c:-(no output)}"
		if valid_hex 40 "$_c"; then
			ID_COMMIT=$_c
		else
			id_fail "git rev-parse $ID_VERSION^{commit} gave no commit: fetch the release tags into this checkout"
		fi
	fi

	# The binary that runs: the nexusd serve process (pidof, then its
	# command line when there are several).
	# shellcheck disable=SC2016 # Expanded on the host.
	hrun 'ps=$(pidof nexusd) || { echo "no nexusd process"; exit 3; }; p=; for i in $ps; do case $(tr "\0" " " </proc/$i/cmdline 2>/dev/null) in *" serve"*) p="$p $i" ;; esac; done; set -- $p; [ $# -eq 1 ] || set -- $ps; [ $# -eq 1 ] || { echo "nexusd PIDs: $ps"; exit 4; }; echo "nexusd pid $1"; sha256sum /proc/$1/exe'
	_s=$(printf '%s\n' "$HX_OUT" | tail -n 1 | cut -d' ' -f1)
	if [ "$HX_RC" -eq 0 ] && valid_hex 64 "$_s"; then
		ID_INSTALLED=$_s
	else
		id_fail "sha256sum /proc/<nexusd pid>/exe failed on the host"
	fi
	if [ -z "$RELEASE_SUM" ]; then
		id_fail "--release-sha256 was not given: pass the published sum of the release's nexusd binary"
	elif valid_hex 64 "$RELEASE_SUM"; then
		ID_RELEASE=$RELEASE_SUM
		[ "$ID_INSTALLED" = "$BLANK" ] || [ "$ID_INSTALLED" = "$ID_RELEASE" ] ||
			id_fail "the running nexusd's sha256 $ID_INSTALLED is not the release's $ID_RELEASE: the run would exercise a different binary from the one shipped"
	else
		id_fail "--release-sha256 is not 64 hex digits: $(shown "$RELEASE_SUM")"
	fi

	hrun 'uname -r'
	_v=$(printf '%s\n' "$HX_OUT" | head -n 1)
	if [ "$HX_RC" -eq 0 ] && printf '%s\n' "$_v" | grep -Eqx '[0-9]+\.[0-9]+[A-Za-z0-9._+~-]*'; then
		ID_KERNEL=$_v
	else
		id_fail "uname -r failed on the host"
	fi
	hrun "docker version -f '{{.Server.Version}}'"
	_v=$(printf '%s\n' "$HX_OUT" | head -n 1)
	if [ "$HX_RC" -eq 0 ] && printf '%s\n' "$_v" | grep -Eqx '[0-9A-Za-z.+~-]+'; then
		ID_ENGINE=$_v
	else
		id_fail "docker version failed on the host"
	fi
	hrun "docker image inspect -f '{{index .RepoDigests 0}}' \"\$(docker inspect -f '{{.Image}}' $(shown "$CTR"))\""
	_v=$(printf '%s\n' "$HX_OUT" | head -n 1)
	if [ "$HX_RC" -eq 0 ] && printf '%s\n' "$_v" | grep -Eqx '[A-Za-z0-9./_-]+@sha256:[0-9a-f]{64}'; then
		ID_DIGEST=$_v
	else
		id_fail "the image digest of container $CTR could not be read (an image without a RepoDigests entry is not the official image)"
	fi

	KERNEL_OK=0
	if kernel_ge 5 3; then
		KERNEL_OK=1
	elif [ "$ID_KERNEL" != "$BLANK" ]; then
		log "  kernel $ID_KERNEL is older than 5.3 (A-31): the reload's SIGHUP needs pidfd_open (D-15), so the run stops before step 3"
	fi
	identity_lines
}

identity_lines() {
	log "  Run identity:"
	log "  - nexusd version: $ID_VERSION"
	log "  - nexusd commit: $ID_COMMIT"
	log "  - PR head: $BLANK"
	log "  - installed binary sha256: $ID_INSTALLED"
	log "  - release binary sha256: $ID_RELEASE"
	log "  - kernel: $ID_KERNEL"
	log "  - Engine version: $ID_ENGINE"
	log "  - image digest: $ID_DIGEST"
}

plan() {
	log ""
	log "== Plan. With --yes the script will, on ${SSH_TARGET:-this host}:"
	case $MODE in
	cleanup)
		log "  - wait for (or cancel, if queued) the operation an interrupted run left, remove"
		log "    $INCDIR/nexus-check-<random>$SUFFIX (and ${SUFFIX}$DSUFFIX), start container $CTR"
		log "    if the run stopped it, run nginx -t and nginx -s reload inside it if the site"
		log "    was ever enabled, compare the sha256 of every other file, and remove the state files in $H_STATE."
		return
		;;
	esac
	log "  - stop at once, with nothing changed, unless step 0 read every Run identity value,"
	log "    the running nexusd's sha256 equals --release-sha256, and the version is a release tag;"
	log "  - use one disposable site, ${SITE:-nexus-check-<random>} (in ${INCDIR:-the include directory}),"
	log "    serving \"nexus-check <random> M1\" on 127.0.0.1:${PORT:-<a spare port>} inside container $CTR;"
	log "  - item 1: nexus capability get, docker inspect of the mounts, docker info's SecurityOptions;"
	if [ "$LIFECYCLE" = 1 ]; then
		log "  - item 2 (--with-lifecycle): nexus nginx stop, start and restart, each read back with"
		log "    docker inspect. WARNING: every site the container serves is offline for a few seconds;"
	else
		log "  - not stop, start or restart nginx (item 2; opt in with --with-lifecycle; without it item 2"
		log "    stays blank and the exit status is 3);"
	fi
	log "  - item 3: update the site (a reload), with the master and workers read from the host's /proc,"
	log "    docker events (no kill), RestartCount and curl; stops before this when the kernel is below 5.3;"
	log "  - item 4: an invalid write to the enabled site, rolled back to the same sha256;"
	log "  - item 5: a valid and an invalid whatIf, with the container's mountinfo and every file under"
	log "    ${ROOTDIR:-the bind directory} unchanged;"
	log "  - item 6: disable the site, then a valid and an invalid write to it, shadow-tested;"
	log "  - remove the site's files (rm, as root on the host: the provider cannot delete), run nginx -t"
	log "    and nginx -s reload inside the container, and check every other file under"
	log "    ${ROOTDIR:-the bind directory} is byte-identical to the snapshot taken first."
	log "  It never edits nginx.conf or another site. If it is interrupted (Ctrl-C once, or SIGTERM),"
	log "  its EXIT trap does the same cleanup. If even that is cut short:"
	log "  sh $PROG --yes --cleanup${SSH_TARGET:+ --ssh $SSH_TARGET}"
}

# --- cleanup (the EXIT trap, the end of a run, and --cleanup) -------------

# loud MESSAGE: a failure the operator must act on, on stderr as well.
loud() {
	log "!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!"
	log "!!! $*"
	log "!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!"
	printf '%s: %s\n' "$PROG" "$*" >&2
}

# remove_site: rm the disposable sites' files as root on the host (the
# provider cannot delete).
# SITE_EXTRA holds further leftover sites a --cleanup without state found.
remove_site() {
	[ -n "$INCDIR" ] || return 0
	for _rs in $SITE $SITE_EXTRA; do
		valid_site "$_rs" || continue
		_q=$(shown "$_rs")
		hrun "cd $(shown "$INCDIR") && { ls -ln -- $_q.* .$_q.* $_q-w.* .$_q-w.* 2>/dev/null; rm -f -- $_q.* .$_q.* $_q-w.* .$_q-w.*; ls -a | grep -F -- $_q || echo '$_rs: no file left'; }"
	done
}

cleanup() {
	trap '' INT TERM HUP
	log ""
	note "== Cleanup"
	CLEANED=1
	KEEP_STATE=0
	NX_TIMEOUT=20
	remove_site
	# Every nginx operation this run may have left open must end: one that
	# rolled back after the rm could have put a file back, so the site is
	# removed again afterwards. A queued one this run submitted is canceled.
	_waited=0
	if [ -n "$NXHOST" ]; then
		_open=$INFLIGHT
		if [ -n "$INFLIGHT" ]; then
			_cj=$(with_timeout 20 "$NEXUS_CLI" --host "$NXHOST" operation get "$INFLIGHT" -o jsonl 2>/dev/null | head -n 1)
			[ "$(json_str status "$_cj")" != Queued ] || nx operation cancel "$INFLIGHT" --yes -o jsonl
		fi
		if nx operation get --filter provider=nginx --filter status=Queued --filter status=Running -o jsonl; then
			_open="$_open $(printf '%s\n' "$NX_OUT" | grep -o '"id":"[^"]*"' | cut -d'"' -f4)"
		fi
		# shellcheck disable=SC2086 # One ID per word.
		for _o in $(printf '%s\n' $_open | sort -u); do
			case $_o in *[!0-9a-f-]*) continue ;; esac
			_waited=1
			note "nginx operation $_o may still run: waiting for it to end"
			op_wait "$_o" 300
			case $OPS in
			Succeeded | Failed | Canceled) ;;
			*)
				KEEP_STATE=1
				result cleanup FAIL "nginx operation $_o has not ended after 300 s; run --yes --cleanup again once it has"
				;;
			esac
		done
	elif [ -n "$INFLIGHT" ]; then
		log "operation $INFLIGHT may still run, and there is no nexus client to ask: waiting 240 s, the longest an nginx operation runs with the default timeouts"
		sleep 240
		_waited=1
	fi
	INFLIGHT=
	[ "$_waited" = 0 ] || remove_site

	dk_state
	if [ "$D_STATUS" != running ] && { [ "$STOPPED_BY_US" = 1 ] || [ "$LIFECYCLE" = 1 ]; }; then
		note "container $CTR is ${D_STATUS:-unknown} at the end of a run that stopped or restarted it: starting it"
		hrun "docker start $(shown "$CTR")"
		sleep 2
		dk_state
		if [ "$D_STATUS" = running ]; then
			STOPPED_BY_US=0
		else
			KEEP_STATE=1
			loud "container $CTR did NOT start (${D_STATUS:-unknown}): every site it serves is DOWN. Look at docker logs $CTR, then run: docker start $CTR"
			result cleanup FAIL "container $CTR did not start; it is ${D_STATUS:-unknown}"
		fi
	elif [ "$D_STATUS" = running ] && [ "$ENABLED_EVER" = 1 ]; then
		# Outside Nexus, and not through the Engine: nginx -s reload inside
		# the container signals the master itself, so the restart policy
		# is untouched (unlike docker kill -s HUP, A-56).
		hrun "docker exec $(shown "$CTR") nginx -t"
		if [ "$HX_RC" -eq 0 ]; then
			workers_of "$D_PID"
			_cw=$WORKERS
			hrun "docker exec $(shown "$CTR") nginx -s reload"
			if wait_reload "$D_PID" "$_cw" 15; then
				log "  (host /proc) master $D_PID, workers $_cw -> $WORKERS: the reload was applied"
			else
				log "  (host /proc) master $D_PID, workers $_cw -> $WORKERS: the reload was NOT applied within 15 s"
			fi
		else
			KEEP_STATE=1
			loud "nginx -t FAILS in container $CTR after the disposable site was removed: it was NOT reloaded. Fix the configuration, then run: docker exec $CTR nginx -s reload"
			result cleanup FAIL "nginx -t fails after the site was removed; nginx was not reloaded"
		fi
	elif [ "$D_STATUS" != running ]; then
		loud "container $CTR is ${D_STATUS:-unknown}, and this run did not stop it (no --with-lifecycle): it was not started"
	fi
	if [ -n "$PORT" ] && [ "$D_STATUS" = running ] && [ -n "$FETCH" ]; then
		fetch
		log "  127.0.0.1:$PORT in container $CTR: $FETCH_STATE"
		if [ "$FETCH_STATE" = refused ]; then
			result cleanup-port PASS "127.0.0.1:$PORT is refused in container $CTR after the site was removed"
		else
			result cleanup-port FAIL "127.0.0.1:$PORT in container $CTR: $FETCH_STATE $(one "$FETCH_BODY")"
		fi
	fi
	if [ -n "$INCDIR" ]; then
		hrun "cd $(shown "$INCDIR") || exit 2; ls -a | grep -E '^\\.?nexus-check-'"
		case $HX_RC in
		1) result cleanup-removed PASS "no nexus-check-* entry is left in $INCDIR" ;;
		0)
			KEEP_STATE=1
			_left=$(printf '%s\n' "$HX_OUT" | tr '\n' ' ')
			loud "nexus-check-* entries are STILL in $INCDIR: $_left- remove them by hand (rm, as root), then docker exec $CTR nginx -t and nginx -s reload"
			result cleanup-removed FAIL "left in $INCDIR: $_left"
			;;
		*)
			KEEP_STATE=1
			loud "$INCDIR could not be listed (exit $HX_RC): whether a nexus-check-* entry is left is unknown - look at it by hand"
			result cleanup-removed FAIL "$INCDIR could not be listed (exit $HX_RC)"
			;;
		esac
	fi
	SNAP_HAD=
	if [ -n "$ROOTDIR" ]; then
		hrun "[ ! -f $H_STATE/snap.before ] || { { $(snap_cmd "$ROOTDIR" "$SITE"); } >$H_STATE/snap.after && diff $H_STATE/snap.before $H_STATE/snap.after; }"
		SNAP_RC=$HX_RC
		hx "[ -f $H_STATE/snap.before ] && echo yes"
		SNAP_HAD=$HX_OUT
	fi
	if [ "$KEEP_STATE" = 0 ]; then
		# Only the files this script wrote, by name, then rmdir: never rm -rf a
		# path the operator can set (CR-2).
		hrun "[ ! -d $H_STATE ] || { rm -f -- $H_STATE/state $H_STATE/state.new $H_STATE/snap.before $H_STATE/snap.after; rmdir $H_STATE; }"
		[ "$HX_RC" -eq 0 ] || loud "$H_STATE was not removed: it holds something this script did not write. Look at it, remove what is not yours, and rmdir it; a new --yes run refuses while it exists"
	else
		log "the state stays in $H_STATE, so that --yes --cleanup can finish the job"
	fi
	return 0
}

final_checks() {
	if [ "${SNAP_HAD:-}" != yes ]; then
		# A run that changed the host must have a snapshot to compare (CR-10).
		[ "$MODE" != main ] || [ "$CHANGED" != 1 ] ||
			result untouched FAIL "there is no snapshot of the bind directory to compare: nothing proves it untouched"
		return 0
	fi
	if [ "${SNAP_RC:-1}" -eq 0 ]; then
		result untouched PASS "every other file under $ROOTDIR is byte-identical to the snapshot (type, mode, owner, size, mtime, sha256)"
	else
		result untouched FAIL "files under $ROOTDIR DIFFER from the snapshot, or could not be read (the diff or error is above) - check them now"
	fi
}

on_exit() {
	_rc=$?
	trap - EXIT
	trap '' INT TERM HUP
	if [ "$CHANGED" = 1 ] && [ "$CLEANED" = 0 ]; then
		note "stopped early (exit $_rc): undoing this run's changes"
		cleanup
		final_checks
		token_check
		verdicts
		summary
	fi
	rm -rf "$TMPD"
	exit "$_rc"
}

# verdicts: the transcript writer (F19). The page's "Run identity" lines and,
# for each NFR-5 item, its expected text, its observed readback and the
# verdict: pass only when they are equal, fail otherwise; an item that did
# not run keeps a blank slot in both.
verdicts() {
	log ""
	log "== The page's sections, filled by this run: copy them into docs/verification/nginx-docker-live.md"
	log ""
	log "## Run identity"
	log ""
	log "- nexusd version: $ID_VERSION"
	log "- nexusd commit: $ID_COMMIT"
	log "- PR head: $BLANK"
	log "- installed binary sha256: $ID_INSTALLED"
	log "- release binary sha256: $ID_RELEASE"
	log "- kernel: $ID_KERNEL"
	log "- Engine version: $ID_ENGINE"
	log "- image digest: $ID_DIGEST"
	log ""
	log "## Transcript"
	_n=1
	while [ "$_n" -le 6 ]; do
		eval "_e=\$EXP$_n _o=\$OBS$_n"
		if [ "$_o" = "$BLANK" ]; then
			_v=$BLANK
		elif [ "$_o" = "$_e" ]; then
			_v=pass
		else
			_v=fail
		fi
		log ""
		log "### NFR-5 item $_n"
		log ""
		log "- expected: $_e"
		log "- observed: $_o"
		log "- verdict: $_v"
		_n=$((_n + 1))
	done
}

summary() {
	log ""
	log "== Summary ($MODE)"
	printf '%s\n' "$RESULTS" | while IFS='|' read -r id st detail; do
		[ -z "$id" ] || log "  $id  $st  $detail"
	done
	[ "${IN_CONTAINER:-0}" = 0 ] || log "  (container: not real-host evidence)"
	log "transcript: $TRANSCRIPT"
}

# token_in [FILE...]: 0 when the token appears in the files (or stdin).
# awk gets the token as its first input line, never through argv or its
# environment.
token_in() {
	{
		printf '%s\n' "$CHECK_TOKEN"
		cat "$@"
	} | awk 'NR == 1 { t = $0; next } index($0, t) { f = 1 } END { exit !f }'
}

token_check() {
	[ -n "$CHECK_TOKEN" ] || return 0
	if token_in "$TRANSCRIPT"; then
		result token-absent FAIL "the token appears in the transcript: delete it and revoke the token"
	else
		result token-absent PASS "the token does not appear in the transcript"
	fi
}

# token_env_check: the environment every child gets (env is one) holds no
# copy of the token.
token_env_check() {
	[ -n "$CHECK_TOKEN" ] || return 0
	if env | token_in; then
		result token-env FAIL "a child process's environment holds the token: every command this script runs could see it"
	else
		result token-env PASS "no child process's environment holds the token (env, run as a child, does not show it)"
	fi
}

# --- the NFR-5 items ------------------------------------------------------

# Item 1 (TC-L1): the capability check is available, with the coverage
# satisfied, on an Engine that is neither rootless nor userns-remapped.
step1() {
	log ""
	note "== NFR-5 item 1: the capability check (TC-L1)"
	nx capability get -o jsonl
	# One provider object per line, whichever key the CLI prints first
	# (it sorts them: actions), then the nginx one.
	_seg=$(printf '%s\n' "$NX_OUT" | awk '{ gsub(/\{"actions":/, "\n{\"actions\":"); gsub(/\{"name":/, "\n{\"name\":"); print }' | grep '"name":"nginx"' | head -n 1)
	_st=$(json_str status "$_seg") _in=$(json_str initSystem "$_seg")
	if [ "$NX_RC" -eq 0 ] && [ "$_st" = enabled ] && [ "$_in" = docker ]; then
		_p1="capability nginx enabled, initSystem docker"
	else
		_p1="capability nginx ${_st:-unknown}, initSystem ${_in:-unknown}$(one " $(json_str reason "$_seg")")"
	fi
	hrun "docker inspect -f '{{json .Mounts}}' $(shown "$CTR")"
	if mounts; then
		_p2="a bind mount covers includeDir"
	else
		_p2="no bind mount covers includeDir $INCDIR"
	fi
	hrun "docker info -f '{{json .SecurityOptions}}'"
	_sec=$HX_OUT
	if [ "$HX_RC" -eq 0 ] && [ -n "$_sec" ]; then
		case $_sec in
		*name=rootless* | *name=userns*) _p3="SecurityOptions $(one "$_sec")" ;;
		*) _p3="SecurityOptions without name=rootless or name=userns" ;;
		esac
	else
		_p3="SecurityOptions unreadable (exit $HX_RC)"
	fi
	# Recorded for "Known before the run": the restart policy, and whether
	# AppArmor confines the container (A-46).
	hrun "docker inspect -f 'RestartPolicy {{.HostConfig.RestartPolicy.Name}}, AppArmorProfile {{.AppArmorProfile}}, image {{.Config.Image}}' $(shown "$CTR")"
	item 1 "$_p1; $_p2; $_p3"
}

# site_add: the disposable site, enabled, serving M1 (the setup of items 2
# and 3). Adding an enabled site reloads nginx, which needs pidfd_open.
site_add() {
	log ""
	note "== Setup: add the disposable site $SITE (M1)"
	M1=$(content M1) M2=$(content M2) M3=$(content M3)
	S1=$(sha_text "$M1") S2=$(sha_text "$M2") S3=$(sha_text "$M3")
	log "  M1 (sha256 $S1):"
	printf '%s\n' "$M1" | sed 's/^/    | /' | tee -a "$TOUT"
	log "  M2 sha256 $S2, M3 sha256 $S3: the same with M2 and M3 as the mark"
	ENABLED_EVER=1
	save_state
	op nginxsite add "$SITE" --content "$M1"
	site_sha "$SITE$SUFFIX"
	fetch
	if [ "$OPS" = Succeeded ] && [ "$SHA" = "$S1" ] && [ "$FETCH_STATE" = served ] && [ "$FETCH_BODY" = "$(marker M1)" ]; then
		SITE_OK=1
		result setup-site PASS "add: Succeeded; sha256sum $S1 = M1's; 127.0.0.1:$PORT in container $CTR serves M1"
	else
		result setup-site FAIL "add: $OPS${OPP:+ $OPP}; sha256sum $SHA (want $S1); $(curl_piece M1)"
	fi
}

# Item 2 (TC-L2): stop, start and restart converge, read back through
# docker inspect.
step2() {
	log ""
	note "== NFR-5 item 2: stop, start and restart (TC-L2)"
	if [ "$LIFECYCLE" != 1 ]; then
		result item-2 NOT-RUN "opt-in: --with-lifecycle (interrupts every site the container serves)"
		return
	fi
	log "WARNING: --with-lifecycle: stopping container $CTR now. Every site it serves is offline until the start below."
	STOPPED_BY_US=1
	save_state
	op nginx stop --yes
	dk_state
	if [ "$OPS" = Succeeded ] && [ "$(json_str state "$OPJ")" = stopped ] && [ "$D_STATUS" = exited ] && [ "$D_PID" = 0 ]; then
		_p1="stop: docker exited, Pid 0, Nexus stopped"
	else
		_p1="stop: $OPS${OPP:+ $OPP}, docker ${D_STATUS:-?} Pid ${D_PID:-?}, Nexus $(json_str state "$OPJ")"
	fi

	op nginx start
	dk_state
	[ "$D_STATUS" != running ] || { STOPPED_BY_US=0; save_state; }
	_mp=$(json_num mainPid "$OPJ")
	if [ "$SITE_OK" = 1 ]; then fetch; _c=$(curl_piece M1); else _c="curl not checked (no site)"; fi
	if [ "$OPS" = Succeeded ] && [ "$(json_str state "$OPJ")" = running ] && [ "$D_STATUS" = running ] &&
		[ -n "$D_PID" ] && [ "$D_PID" != 0 ] && [ "$_mp" = "$D_PID" ]; then
		_p2="start: docker running, Pid = Nexus mainPid, $_c"
	else
		_p2="start: $OPS${OPP:+ $OPP}, docker ${D_STATUS:-?} Pid ${D_PID:-?}, Nexus $(json_str state "$OPJ") mainPid ${_mp:-null}, $_c"
	fi

	_op=$D_PID _os=$D_STARTED
	# A restart stops the container before it starts it: if it fails midway,
	# the container stays stopped, and the cleanup must start it.
	STOPPED_BY_US=1
	save_state
	op nginx restart
	dk_state
	[ "$D_STATUS" != running ] || { STOPPED_BY_US=0; save_state; }
	_mp=$(json_num mainPid "$OPJ")
	if [ "$SITE_OK" = 1 ]; then fetch; _c=$(curl_piece M1); else _c="curl not checked (no site)"; fi
	if [ "$OPS" = Succeeded ] && [ "$(json_str state "$OPJ")" = running ] && [ "$D_STATUS" = running ] &&
		[ -n "$D_PID" ] && [ "$D_PID" != "$_op" ] && [ "$D_STARTED" != "$_os" ] && [ "$_mp" = "$D_PID" ]; then
		_p3="restart: docker running, new Pid and StartedAt, Pid = Nexus mainPid, $_c"
	else
		_p3="restart: $OPS${OPP:+ $OPP}, docker ${D_STATUS:-?} Pid $_op -> ${D_PID:-?} StartedAt $_os -> ${D_STARTED:-?}, Nexus mainPid ${_mp:-null}, $_c"
	fi
	item 2 "$_p1; $_p2; $_p3"
}

# host_time: T, the host's clock in Unix seconds.
host_time() {
	hx 'date +%s'
	T=$HX_OUT
	valid_num "$T" || T=
}

# Item 3 (TC-L3): a reload of a valid change is confirmed, with the master
# and workers read from the host's /proc, no Engine kill and no restart.
step3() {
	log ""
	note "== NFR-5 item 3: a reload, read back from the host's /proc (TC-L3)"
	dk_state
	_P=$D_PID _S=$D_STARTED _N=$D_RESTARTS
	if valid_num "$_P"; then
		hrun "readlink /proc/$_P/exe"
		_exe=$HX_OUT
		hrun "readlink /proc/$_P/ns/pid; readlink /proc/1/ns/pid"
		_nsp=$(printf '%s\n' "$HX_OUT" | sed -n 1p) _ns1=$(printf '%s\n' "$HX_OUT" | sed -n 2p)
		hrun "tr '\\0' ' ' </proc/$_P/cmdline; echo"
		_cmd=$HX_OUT
	else
		_exe=unknown _nsp='' _ns1='' _cmd=unknown
	fi
	show_workers "$_P"
	_w0=$WORKERS
	host_time
	_t0=$T
	log "  t0 (host clock): ${_t0:-unknown}"

	op nginxsite update "$SITE" --content "$M2" --if-match "$S1"
	_v=$(json_str verdict "$OPJ") _mp=$(json_num masterPid "$OPJ")
	wait_reload "$_P" "$_w0" 15 || true
	dk_state
	show_workers "$_P"
	_w1=$WORKERS
	fetch
	host_time
	_t1=$T
	log "  t1 (host clock): ${_t1:-unknown}"
	_ev=unread
	if [ -n "$_t0" ] && [ -n "$_t1" ]; then
		# date +%s truncates to whole seconds, and docker events takes --until
		# as exactly that second: an Engine kill in the rest of t1's second
		# would be filtered out. So the window ends at t1 + 1, read once the
		# host's clock has passed it (CR-9).
		_u=$((_t1 + 1))
		_k=0
		while [ "$_k" -lt 5 ]; do
			host_time
			{ [ -n "$T" ] && [ "$T" -ge "$_u" ]; } && break
			sleep 1
			_k=$((_k + 1))
		done
		hrun "timeout 30 docker events --since $_t0 --until $_u --filter container=$(shown "$CTR") --filter event=kill"
		[ "$HX_RC" -ne 0 ] || _ev=$HX_OUT
	fi

	if [ "$OPS" = Succeeded ] && [ "$_v" = confirmed ]; then _a="verdict confirmed"; else _a="verdict ${_v:-none} ($OPS${OPP:+ $OPP})"; fi
	if [ -n "$_P" ] && [ "$_mp" = "$_P" ]; then _b="masterPid = .State.Pid"; else _b="masterPid ${_mp:-none}, .State.Pid ${_P:-none}"; fi
	_c="workers replaced"
	[ -n "$_w1" ] || _c="workers $_w0 -> none"
	for _o in $_w0; do
		case " $_w1 " in *" $_o "*) _c="workers $_w0 -> $_w1" ;; esac
	done
	[ -n "$_w0" ] || _c="workers none -> ${_w1:-none}"
	if [ -n "$_P" ] && [ "$D_PID" = "$_P" ] && [ "$D_STARTED" = "$_S" ] && [ "$D_RESTARTS" = "$_N" ]; then
		_d=".State.Pid, StartedAt and RestartCount unchanged"
	else
		_d=".State.Pid $_P -> $D_PID, StartedAt $_S -> $D_STARTED, RestartCount $_N -> $D_RESTARTS"
	fi
	case $_ev in
	'') _e="no kill event" ;;
	unread) _e="docker events unread" ;;
	*) _e="kill events: $(one "$_ev")" ;;
	esac
	_f=$(curl_piece M2)
	if [ "$_exe" = "$CTR_NGINX" ]; then _g="exe $CTR_NGINX"; else _g="exe $(one "$_exe")"; fi
	case $_cmd in "nginx: master process"*) _h="cmdline nginx: master process" ;; *) _h="cmdline $(one "$_cmd")" ;; esac
	if [ -n "$_nsp" ] && [ -n "$_ns1" ] && [ "$_nsp" != "$_ns1" ]; then
		_i="pid namespace differs from the host init"
	else
		_i="pid namespace ${_nsp:-unread}, the host init ${_ns1:-unread}"
	fi
	item 3 "$_a; $_b; $_c; $_d; $_e; $_f; $_g; $_h; $_i"
}

# Item 4 (TC-L4): a bad enabled-site write fails, is restored to the same
# sha256, and nginx still serves.
step4() {
	log ""
	note "== NFR-5 item 4: an invalid write to the enabled site (TC-L4)"
	site_sha "$SITE$SUFFIX"
	_s0=$SHA
	dk_state
	show_workers "$D_PID"
	_w0=$WORKERS
	op nginxsite update "$SITE" --content "$BAD_CONTENT"
	site_sha "$SITE$SUFFIX"
	_s1=$SHA
	fetch
	show_workers "$D_PID"
	if [ "$OPS" = Failed ] && [ "$OPP" = nginx-config-invalid ]; then _a="Failed nginx-config-invalid"; else _a="$OPS${OPP:+ $OPP}"; fi
	if [ "$_s0" != absent ] && [ "$_s1" = "$_s0" ]; then _b="sha256sum = the pre-write sha256"; else _b="sha256sum $_s0 -> $_s1"; fi
	if [ -n "$_w0" ] && [ "$WORKERS" = "$_w0" ]; then _d="workers unchanged"; else _d="workers ${_w0:-none} -> ${WORKERS:-none}"; fi
	item 4 "$_a; $_b; $(curl_piece M2); $_d"
}

# Item 5 (TC-L5): whatIf returns a verdict and leaves no trace in the
# container or under the bind directory.
step5() {
	log ""
	note "== NFR-5 item 5: whatIf, valid and invalid (TC-L5)"
	mountinfo
	_m0=$MI
	hx "{ $(snap_cmd "$ROOTDIR"); }"
	_l0=$HX_OUT
	log "  under $ROOTDIR: $(printf '%s\n' "$_l0" | grep -c .) entries (type, mode, owner, size, mtime, sha256):"
	printf '%s\n' "$_l0" | sed 's/^/    /' | tee -a "$TOUT"
	op nginxsite add "$SITE_W" --content "$(content M5 "$SITE_W")" --what-if
	if [ "$OPS" = Succeeded ] && [ "$(json_bool valid "$OPJ")" = true ]; then _a="valid whatIf: Succeeded, valid true"; else _a="valid whatIf: $OPS${OPP:+ $OPP}, valid $(json_bool valid "$OPJ")"; fi
	op nginxsite add "$SITE_W" --content "$BAD_CONTENT" --what-if
	if [ "$OPS" = Succeeded ] && [ "$(json_bool valid "$OPJ")" = false ]; then _b="invalid whatIf: Succeeded, valid false"; else _b="invalid whatIf: $OPS${OPP:+ $OPP}, valid $(json_bool valid "$OPJ")"; fi
	mountinfo
	_m1=$MI
	hx "{ $(snap_cmd "$ROOTDIR"); }"
	_l1=$HX_OUT
	printf '%s\n' "$_l0" >"$TMPD/l0"
	printf '%s\n' "$_l1" >"$TMPD/l1"
	if [ "$_m0" = "$_m1" ] && [ "${_m0#unreadable}" = "$_m0" ]; then _c="mountinfo unchanged"; else _c="mountinfo $_m0 -> $_m1"; fi
	if [ -n "$_l0" ] && cmp -s "$TMPD/l0" "$TMPD/l1"; then
		_d="listing and sha256 under the bind directory unchanged"
	else
		log "  under $ROOTDIR, before and after:"
		diff "$TMPD/l0" "$TMPD/l1" | tee -a "$TOUT"
		_d="listing or sha256 under the bind directory changed"
	fi
	item 5 "$_a; $_b; $_c; $_d"
}

# Item 6 (TC-L6): a disabled-site write is shadow-tested.
step6() {
	log ""
	note "== NFR-5 item 6: writes to the disabled site (TC-L6)"
	op nginxsite stop "$SITE" --yes
	site_sha "$SITE$SUFFIX$DSUFFIX"
	if [ "$OPS" = Succeeded ] && [ "$SHA" = "$S2" ]; then _a="disable Succeeded"; else _a="disable $OPS${OPP:+ $OPP}, $SITE$SUFFIX$DSUFFIX sha256 $SHA (want $S2)"; fi
	mountinfo
	_m0=$MI
	op nginxsite update "$SITE" --content "$M3" --if-match "$S2"
	site_sha "$SITE$SUFFIX$DSUFFIX"
	if [ "$OPS" = Succeeded ] && [ "$SHA" = "$S3" ] && [ "$(json_bool reloaded "$OPJ")" = false ]; then
		_b="valid write Succeeded, sha256sum = sha256 of the sent text, not reloaded"
	else
		_b="valid write $OPS${OPP:+ $OPP}, sha256sum $SHA (sent $S3), reloaded $(json_bool reloaded "$OPJ")"
	fi
	op nginxsite update "$SITE" --content "$BAD_CONTENT"
	site_sha "$SITE$SUFFIX$DSUFFIX"
	if [ "$OPS" = Failed ] && [ "$OPP" = nginx-config-invalid ] && [ "$SHA" = "$S3" ]; then
		_c="invalid write Failed nginx-config-invalid, sha256sum unchanged"
	else
		_c="invalid write $OPS${OPP:+ $OPP}, sha256sum $SHA (was $S3)"
	fi
	mountinfo
	if [ "$_m0" = "$MI" ] && [ "${_m0#unreadable}" = "$_m0" ]; then _d="mountinfo unchanged"; else _d="mountinfo $_m0 -> $MI"; fi
	item 6 "$_a; $_b; $_c; $_d"
}

# --- main ----------------------------------------------------------------

trap on_exit EXIT
trap 'exit 130' INT TERM HUP

# state_dir_ours: --cleanup deletes files in $H_STATE, so it refuses a directory
# that is not this script's: a symlink, one holding anything but the files the
# script writes, or one holding none of them (CR-2). An absent one is fine.
state_dir_ours() {
	# shellcheck disable=SC2016 # Expanded on the host.
	hx 'd='"$H_STATE"'; [ -e "$d" ] || [ -L "$d" ] || exit 0; [ ! -L "$d" ] || exit 3; [ -d "$d" ] || exit 3; n=0; for f in "$d"/* "$d"/.[!.]* "$d"/..?*; do [ -e "$f" ] || [ -L "$f" ] || continue; case ${f##*/} in state | state.new | snap.before | snap.after) n=$((n + 1)) ;; *) exit 4 ;; esac; done; [ "$n" -gt 0 ] || exit 5'
	case $HX_RC in
	0) ;;
	3) refuse "$H_STATE is a symlink or not a directory: --cleanup will not touch it" ;;
	4) refuse "$H_STATE holds files this script did not write: --cleanup deletes only state, state.new, snap.before and snap.after there, so it will not touch it. Is NGINX_DOCKER_CHECK_STATE a directory of something else?" ;;
	5) refuse "$H_STATE exists but holds none of this script's files (state, state.new, snap.before, snap.after): it is not an earlier run's. Remove it by hand if it is yours" ;;
	*) refuse "could not inspect $H_STATE (exit $HX_RC): $HX_OUT" ;;
	esac
}

host_root
host_timeout
header
valid_num "$SNAP_MAX" && [ "$SNAP_MAX" -gt 0 ] || refuse "NGINX_DOCKER_CHECK_SNAP_MAX is a positive number: $(shown "$SNAP_MAX")"
if [ "$MODE" = cleanup ]; then
	token_env_check
	state_dir_ours
	if load_state; then
		log "state of the interrupted run ($H_STATE/state):"
		printf '%s\n' "$STATE_TEXT" | sed 's/^/  /' | tee -a "$TOUT"
		setup_client || log "(no NEXUS_TOKEN and no --nexus-host: an operation a run left cannot be asked about)"
	else
		setup_client || log "(no NEXUS_TOKEN and no --nexus-host: the provider cannot be asked)"
		provider || refuse "without state in $H_STATE, --cleanup needs the provider (NEXUS_TOKEN or --nexus-host) to name the include directory"
		hx "cd $(shown "$INCDIR") && ls -a | grep -E '^\\.?nexus-check-[0-9a-f]{8}' | sed -n 's/^\\.\\{0,1\\}\\(nexus-check-[0-9a-f]\\{8\\}\\).*/\\1/p' | sort -u"
		SITE=$(printf '%s\n' "$HX_OUT" | head -n 1)
		SITE_EXTRA=$(printf '%s\n' "$HX_OUT" | sed -n '2,$p' | tr '\n' ' ')
		log "no state in $H_STATE; disposable sites in $INCDIR: ${SITE:-none} ${SITE_EXTRA}"
		# Without state, a site of this script that exists may have been
		# enabled: reload to be safe.
		[ -z "$SITE" ] || ENABLED_EVER=1
	fi
	hx "docker exec $(shown "$CTR") curl --version"
	if [ "$HX_RC" -eq 0 ]; then
		FETCH=curl
	else
		hx "docker exec $(shown "$CTR") wget --help"
		case $HX_OUT in *[Uu]sage*) FETCH=wget ;; esac
	fi
	plan
	[ "$YES" = 1 ] || { log ""; log "nothing was changed: re-run with --yes to do the above"; exit 0; }
	CHANGED=1
	cleanup
	final_checks
	token_check
	CHANGED=0
	summary
	[ "$FAILS" -eq 0 ] || exit 1
	exit 0
fi

hx "[ -e $H_STATE ]"
if [ "$HX_RC" -eq 0 ]; then
	hrun "ls -la $H_STATE; cat $H_STATE/state"
	[ "$YES" = 0 ] || refuse "an earlier run did not finish ($H_STATE exists): run with --yes --cleanup first"
	log "WARNING: an earlier run did not finish ($H_STATE exists): --yes refuses until --yes --cleanup has run"
fi
setup_client_rc=0
setup_client || setup_client_rc=1
token_env_check
if [ "$setup_client_rc" = 1 ] && [ "$YES" = 1 ]; then
	refuse "NEXUS_TOKEN is not set (or pass --nexus-host). Create one on the host: nexusd token create --name nginx-docker-check --scope nginx:read --scope nginx:write --scope nginx:config --scope nexusd:read --expires 1d"
fi
log ""
note "== Facts"
log "\$ $(shown "$NEXUS_CLI" --version)"
"$NEXUS_CLI" --version 2>&1 | tee -a "$TOUT"
provider
identity
log ""
note "== Facts: the bind mount and a spare port"
mounts || log "  no bind mount of container $CTR covers ${INCDIR:-the include directory (not asked)}"
RAND=$(rand_hex8)
SITE=nexus-check-$RAND
SITE_W=$SITE-w
if [ -n "$ROOTDIR" ]; then
	pick_port || log "  (no port picked: container $CTR's sockets could not be read)"
fi
plan
if [ "$YES" != 1 ]; then
	log ""
	[ -z "$ID_FAIL" ] || log "With --yes, the run would stop at step 0: $ID_FAIL"
	log "nothing was changed: re-run with --yes to do the above"
	exit 0
fi
[ -z "$ID_FAIL" ] || refuse "step 0 stopped the run before step 1, with nothing changed: $ID_FAIL"
[ "$PROVIDER_OK" = 1 ] || refuse "the provider is not running nginx with runtime: docker (nexus nginx get, above)"
[ -n "$ROOTDIR" ] || refuse "no bind mount of container $CTR covers the include directory $INCDIR"
[ -n "$PORT" ] || refuse "no spare port inside container $CTR"
{ [ "$LIFECYCLE" != 1 ] || [ "$KERNEL_OK" = 1 ]; } ||
	refuse "--with-lifecycle on kernel $ID_KERNEL (older than 5.3, A-31): the run would stop and restart nginx for a result that cannot pass; nothing was changed. Run without --with-lifecycle, or on a newer kernel"
fetch_tool
log "  readback of the test port with: docker exec $CTR $FETCH"
hx "cd $(shown "$INCDIR") || exit 2; ls -a | grep -E '^\\.?nexus-check-'"
[ "$HX_RC" -eq 1 ] || refuse "$INCDIR already has nexus-check-* entries (${HX_OUT:-it could not be listed}): an earlier run left them; run with --yes --cleanup, or remove them by hand"

snap_count "$ROOTDIR"
{ valid_num "$SNAP_N" && [ "$SNAP_N" -gt 0 ]; } || refuse "cannot list $ROOTDIR on the host, so there is nothing to snapshot: ${HX_OUT:-no output}"
[ "$SNAP_N" -le "$SNAP_MAX" ] || refuse "$ROOTDIR holds more than $SNAP_MAX entries, too many to hash before and after: bind a smaller directory, or raise NGINX_DOCKER_CHECK_SNAP_MAX"

CHANGED=1
save_state || refuse "cannot write the state in $H_STATE on the host: the cleanup of an interrupted run needs it"
hrun "{ $(snap_cmd "$ROOTDIR" "$SITE"); } >$H_STATE/snap.before && wc -l <$H_STATE/snap.before"
_sn=$(printf '%s\n' "$HX_OUT" | tail -n 1 | tr -d ' ')
{ [ "$HX_RC" -eq 0 ] && valid_num "$_sn" && [ "$_sn" -gt 0 ]; } || refuse "the snapshot of $ROOTDIR failed or is empty (exit $HX_RC): the untouched check would compare nothing"
step1
if [ "$KERNEL_OK" = 1 ]; then
	site_add
else
	result 0-kernel FAIL "kernel $ID_KERNEL is older than 5.3 (A-31): no site is added, and the run stops before item 3"
fi
step2
if [ "$KERNEL_OK" = 1 ] && [ "$SITE_OK" = 1 ]; then
	step3
	step4
	step5
	step6
elif [ "$KERNEL_OK" = 1 ]; then
	log "the disposable site could not be added (setup-site): items 3 to 6 are not run"
fi
cleanup
final_checks
token_check
CHANGED=0
# Exit 0 needs an untouched result (a FAIL exits 1 above), not only the six items.
printf '%s\n' "$RESULTS" | grep -q '^untouched|' || result untouched FAIL "no untouched result was recorded"
verdicts
summary
[ "$FAILS" -eq 0 ] || exit 1
_n=1
while [ "$_n" -le 6 ]; do
	eval "_o=\$OBS$_n"
	[ "$_o" != "$BLANK" ] || INCONCL=$((INCONCL + 1))
	_n=$((_n + 1))
done
[ "$INCONCL" -eq 0 ] || exit 3
exit 0
