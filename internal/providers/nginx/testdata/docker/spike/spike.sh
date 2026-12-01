#!/bin/sh
# SPDX-FileCopyrightText: 2026 Mauktik Gandhi
# SPDX-License-Identifier: Apache-2.0
#
# spike.sh: the nginx-docker-runtime contract spike (WI 1.4). It runs one
# official-image nginx container on a rootful Docker Engine with runc and
# records, from the host, what the shipped docker mode relies on: the exe
# link forms (A-7), the exec's host PID and a pidfd kill (A-9), 100
# locked-thread joins (A-1, A-43), the D-13 confinement of a forked
# stand-in and of the image's own nginx -t (A-3 to A-5, A-40, A-41, A-44
# to A-48), the dev/ino identity (A-27) and a tmpfs over an fd (A-28),
# then the same confinement with Pdeathsig on the fork as a negative
# control (confine-pdeathsig.txt).
# See README.md beside it; dockerspike_test.go recomputes the verdicts.
#
# usage: sh spike.sh [--yes] --out DIR [--keep] [--host-kind KIND]
#
# Without --yes it prints the plan and touches nothing. With --yes it must
# run as root on the Docker host, with the probe built for that host
# (CGO_ENABLED=0 GOOS=linux go build -trimpath -o probe ./probe) beside
# this script, or named by SPIKE_PROBE. --host-kind is real-host (the
# default) or harness-nested (test/harness/run.sh spike). --keep leaves the
# container and the work directory in place. Every readback is scrubbed
# before it is written to DIR (CON-1): the work directory becomes
# /srv/nginx, the container ID the placeholder below, its 12-hex prefix
# the placeholder hostname, and the container name nginx.
set -eu

# The official image at the tag WI 5.1's harness run, WI 6.1 and WI 6.2 use.
# A change of the tag re-runs the spike.
IMAGE=nginx:1.30.8
PLACEHOLDER_ID=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
PLACEHOLDER_HOST=0123456789ab
SOCK=/var/run/docker.sock

yes=
keep=
out=
kind=real-host
W=
cname=
seed=
cid=

usage() {
	echo "usage: sh spike.sh [--yes] --out DIR [--keep] [--host-kind real-host|harness-nested]" >&2
	exit 2
}

while [ $# -gt 0 ]; do
	case $1 in
	--yes) yes=1 ;;
	--keep) keep=1 ;;
	--out)
		[ $# -ge 2 ] || usage
		out=$2
		shift
		;;
	--host-kind)
		[ $# -ge 2 ] || usage
		case $2 in
		real-host | harness-nested) kind=$2 ;;
		*) usage ;;
		esac
		shift
		;;
	*) usage ;;
	esac
	shift
done
[ -n "$out" ] || usage

here=$(cd "$(dirname "$0")" && pwd)
probe=${SPIKE_PROBE:-$here/probe}

if [ -z "$yes" ]; then
	cat <<EOF
spike: plan only; nothing runs without --yes. With --yes, as root:
  1. env.txt: kernel, Engine, containerd and runc versions, storage driver,
     cgroup version, SecurityOptions, AppArmor, and the repo digest of
     $IMAGE (pulled when absent). A rootless or userns-remap Engine is
     refused with exit 2 before anything starts.
  2. Pick a random marker port in 20000-29999 that the host refuses
     (probe hostdial, up to 5 tries), seed a mktemp -d work directory from
     the image's /etc/nginx with docker create and docker cp, add a marker
     site on 127.0.0.1:<port> and extra/marker, and start one container
     named nexus-spike-<random> with --restart no, the work directory on
     /etc/nginx and extra on /etc/nginx/conf.d/extra (read-only).
  3. proc-master.txt: the master's host /proc (exe, namespaces, cmdline,
     Uid, CapBnd, CapEff, cgroup, AppArmor label) and the inspect's
     AppArmorProfile and ProcessLabel.
  4. exec-pid.txt: an exec of sleep 30 over the raw API (curl
     --unix-socket $SOCK), its host /proc, exec_path, a probe
     pidfd-kill, and ExecInspect after.
  5. join.txt: probe join, 100 joins of mnt, net, uts, ipc and pid.
  6. confine.txt: probe confine, the D-13 sequence and its stand-in,
     forked without Pdeathsig. 6a. confine-pdeathsig.txt: the same with
     probe confine --neg-pdeathsig, the negative control.
  7. devino.txt: probe devino.
  8. tmpfs.txt: probe tmpfs, and the mountinfo and tree hashes from
     before step 5 to after step 8.
  9. Cleanup: docker rm -f of the container and rm -rf of the work
     directory (both kept with --keep).
Host kind: $kind. Readbacks are scrubbed, then written to $out.
EOF
	exit 0
fi

# Refuse an Engine whose root is not the host's root before anything else.
secopts=$(docker info -f '{{.SecurityOptions}}') || {
	echo "spike: docker info failed" >&2
	exit 2
}
case $secopts in
*name=rootless*)
	echo "spike: refusing: the Engine is rootless ($secopts); the spike needs a rootful Engine" >&2
	exit 2
	;;
*name=userns*)
	echo "spike: refusing: the Engine runs with userns-remap ($secopts); the spike needs a rootful Engine without it" >&2
	exit 2
	;;
esac
[ "$(id -u)" = 0 ] || {
	echo "spike: run as root" >&2
	exit 2
}
for t in curl sha256sum od readlink mktemp find sort sed tr cut awk; do
	command -v "$t" >/dev/null 2>&1 || {
		echo "spike: $t is required" >&2
		exit 2
	}
done
[ -x "$probe" ] || {
	echo "spike: no probe at $probe (build it, or set SPIKE_PROBE)" >&2
	exit 2
}
[ -S "$SOCK" ] || {
	echo "spike: no Engine socket at $SOCK" >&2
	exit 2
}
runtime=$(docker info -f '{{.DefaultRuntime}}')
[ "$runtime" = runc ] || {
	echo "spike: the default runtime is $runtime, not runc" >&2
	exit 2
}

cleanup() {
	rc=$?
	trap - EXIT
	if [ -n "$seed" ]; then
		docker rm -f "$seed" >/dev/null 2>&1 || true
	fi
	if [ -n "$keep" ]; then
		[ -z "$cname" ] || echo "spike: --keep: container $cname left running" >&2
		[ -z "$W" ] || echo "spike: --keep: work directory $W left in place" >&2
	else
		if [ -n "$cname" ]; then
			docker rm -f "$cname" >/dev/null 2>&1 || rc=1
		fi
		if [ -n "$W" ]; then
			rm -rf "$W" || rc=1
		fi
	fi
	exit $rc
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

say() { echo "spike: $*" >&2; }
die() {
	echo "spike: FAIL: $*" >&2
	exit 1
}

# rand_hex N prints 2N lowercase hex digits from /dev/urandom.
rand_hex() { od -An -N"$1" -tx1 /dev/urandom | tr -d ' \n'; }
rand_u16() { od -An -N2 -tu2 /dev/urandom | tr -d ' \n'; }

docker image inspect "$IMAGE" >/dev/null 2>&1 || docker pull -q "$IMAGE" >/dev/null

# 1. env.txt
kernel=$(uname -r)
engine=$(docker version -f '{{.Server.Version}}')
comps=$(docker version -f '{{range .Server.Components}}{{.Name}}={{.Version}};{{end}}')
containerd_v=$(printf '%s\n' "$comps" | tr ';' '\n' | sed -n 's/^containerd=//p')
runc_v=$(printf '%s\n' "$comps" | tr ';' '\n' | sed -n 's/^runc=//p')
digest=$(docker image inspect -f '{{range .RepoDigests}}{{println .}}{{end}}' "$IMAGE" | sed -n '/^nginx@sha256:/p;/^docker.io\/library\/nginx@sha256:/p' | head -n 1)
[ -n "$digest" ] || die "no repo digest for $IMAGE"
date_v=$(date -u +%Y-%m-%d)
if [ -r /sys/module/apparmor/parameters/enabled ]; then
	apparmor=$(cat /sys/module/apparmor/parameters/enabled)
else
	apparmor=absent
fi

W=$(mktemp -d)
chmod 0755 "$W"
mkdir "$W/raw"

# header COMMAND prints the provenance header of a readback.
header() {
	printf '# host-kind: %s\n# kernel: %s\n# engine: %s\n# runc: %s\n# image-digest: %s\n# date: %s\n# command: %s\n' \
		"$kind" "$kernel" "$engine" "$runc_v" "$digest" "$date_v" "$1"
}

# scrub applies CON-1 to stdin: the work directory, the container ID, its
# 12-hex prefix and the container name, then every 64-hex string in the
# D-13 keys (a cgroup path names the container).
scrub() {
	wq=$(printf '%s' "$W" | sed 's/[.[\*^$]/\\&/g')
	set -- -e "s|$wq|/srv/nginx|g"
	if [ -n "$cid" ]; then
		set -- "$@" -e "s/$cid/$PLACEHOLDER_ID/g" -e "s/$(printf '%s' "$cid" | cut -c1-12)/$PLACEHOLDER_HOST/g"
	fi
	if [ -n "$cname" ]; then
		set -- "$@" -e "s/$cname/nginx/g"
	fi
	for k in cgroup stand_cgroup apparmor stand_apparmor; do
		set -- "$@" -e "/^$k=/s/[0-9a-f]\{64\}/$PLACEHOLDER_ID/g"
	done
	sed "$@"
}

# emit NAME COMMAND BODY scrubs the header and body and writes $out/NAME.
emit() {
	header "$2" >"$W/raw/$1"
	cat "$3" >>"$W/raw/$1"
	scrub <"$W/raw/$1" >"$W/raw/$1.scrubbed"
	if grep -Eq '/(Users|home)/[A-Za-z0-9._-]' "$W/raw/$1.scrubbed"; then
		die "$1 names a home directory after the scrub; nothing written"
	fi
	mkdir -p "$out"
	cp "$W/raw/$1.scrubbed" "$out/$1"
	say "wrote $1"
}

{
	echo "kernel=$kernel"
	echo "engine=$engine"
	echo "containerd=$containerd_v"
	echo "runc=$runc_v"
	echo "driver=$(docker info -f '{{.Driver}}')"
	echo "cgroup=$(docker info -f '{{.CgroupVersion}}')"
	echo "security_options=$secopts"
	echo "apparmor=$apparmor"
	echo "image_digest=$digest"
} >"$W/env.body"
emit env.txt "uname -r; docker version; docker info; docker image inspect $IMAGE" "$W/env.body"

# 2. Setup. The marker port must be refused in the host's network namespace.
tries=0
while :; do
	tries=$((tries + 1))
	if [ $tries -gt 5 ]; then
		echo "spike: no refused marker port in 5 tries; nothing started" >&2
		exit 2
	fi
	port=$((20000 + $(rand_u16) % 10000))
	r=$("$probe" hostdial --port "$port" | sed -n 's/^result=//p')
	[ "$r" != refused ] || break
	say "port $port: $r; picking again"
done
marker=$(rand_hex 16)
mkdir "$W/nginx" "$W/extra"
seed=nexus-spike-seed-$(rand_hex 4)
docker create --name "$seed" "$IMAGE" >/dev/null
docker cp "$seed:/etc/nginx/." "$W/nginx/"
docker rm "$seed" >/dev/null
seed=
printf 'server { listen 127.0.0.1:%s; location / { return 200 "%s"; } }\n' "$port" "$marker" \
	>"$W/nginx/conf.d/nexus-spike-marker.conf"
printf '%s\n' "$marker" >"$W/extra/marker"
cname=nexus-spike-$(rand_hex 6)
docker run -d --name "$cname" --restart no -v "$W/nginx:/etc/nginx" \
	-v "$W/extra:/etc/nginx/conf.d/extra:ro" "$IMAGE" >/dev/null
i=0
until [ "$(docker inspect -f '{{.State.Running}}' "$cname")" = true ]; do
	i=$((i + 1))
	[ $i -le 30 ] || die "container $cname not running after 30 s"
	sleep 1
done
cid=$(docker inspect -f '{{.Id}}' "$cname")
P=$(docker inspect -f '{{.State.Pid}}' "$cname")
# The entrypoint script execs nginx as the same PID: wait for the master's
# title, then a second for its workers (the exe link is what A-7 checks, so
# it is not what this waits on).
i=0
until tr '\000' ' ' <"/proc/$P/cmdline" | grep -q '^nginx: master process'; do
	i=$((i + 1))
	[ $i -le 30 ] || die "PID $P has no nginx master title after 30 s"
	sleep 1
done
sleep 1
say "container started; marker port $port"

# 3. proc-master.txt
aa_profile=$(docker inspect -f '{{.AppArmorProfile}}' "$cname")
label=-
for a in attr/apparmor/current attr/current; do
	if v=$(cat "/proc/$P/$a" 2>/dev/null) && [ -n "$v" ]; then
		label=$(printf '%s' "$v" | tr -d '\000')
		break
	fi
done
{
	echo "pid=$P"
	echo "exe=$(readlink "/proc/$P/exe")"
	for n in pid mnt net uts ipc; do
		echo "ns_$n=$(readlink "/proc/$P/ns/$n")"
	done
	echo "host_ns_pid=$(readlink /proc/1/ns/pid)"
	echo "cmdline=$(tr '\000' ' ' <"/proc/$P/cmdline" | sed 's/ *$//')"
	echo "uid=$(awk '$1 == "Uid:" { print $2, $3, $4, $5 }' "/proc/$P/status")"
	echo "cap_bnd=$(awk '$1 == "CapBnd:" { print $2 }' "/proc/$P/status")"
	echo "cap_eff=$(awk '$1 == "CapEff:" { print $2 }' "/proc/$P/status")"
	echo "cap_last=$(cat /proc/sys/kernel/cap_last_cap)"
	echo "cgroup=$(tr '\n' ';' <"/proc/$P/cgroup" | sed 's/;*$//')"
	echo "apparmor=$label"
	echo "apparmor_profile=$aa_profile"
	echo "process_label=$(docker inspect -f '{{.ProcessLabel}}' "$cname")"
} >"$W/proc-master.body"
emit proc-master.txt "readlink, tr, awk and cat of host /proc/$P; docker inspect $cname" "$W/proc-master.body"

# 4. exec-pid.txt, over the raw API as WI 2.1 captures it.
api() { curl -sS --unix-socket "$SOCK" -H 'Content-Type: application/json' "$@"; }
json_num() { sed -n "s/.*\"$1\":\([0-9-]*\).*/\1/p"; }
json_word() { sed -n "s/.*\"$1\":\([a-z]*\).*/\1/p"; }
body='{"User":"0","WorkingDir":"/","AttachStdin":false,"AttachStdout":true,"AttachStderr":true,"Tty":false,"Cmd":["sleep","30"]}'
eid=$(api -X POST -d "$body" "http://127.0.0.1/containers/$cid/exec" | sed -n 's/.*"Id":"\([0-9a-f]*\)".*/\1/p')
[ -n "$eid" ] || die "ExecCreate returned no Id"
api -X POST -d '{"Detach":true,"Tty":false}' "http://127.0.0.1/exec/$eid/start" >/dev/null
i=0
while :; do
	ins=$(api "http://127.0.0.1/exec/$eid/json")
	epid=$(printf '%s' "$ins" | json_num Pid)
	running=$(printf '%s' "$ins" | json_word Running)
	[ "$running" != true ] || [ "${epid:-0}" -le 0 ] || break
	i=$((i + 1))
	[ $i -le 50 ] || die "the exec did not start (Running $running, Pid $epid)"
	sleep 0.1
done
e_exe=$(readlink "/proc/$epid/exe")
e_ns=$(readlink "/proc/$epid/ns/pid")
e_cmd=$(tr '\000' ' ' <"/proc/$epid/cmdline" | sed 's/ *$//')
# shellcheck disable=SC2016 # the command substitution runs in the container
exec_path=$(docker exec "$cname" sh -c 'readlink -f "$(command -v sleep)"')
master_ns=$(readlink "/proc/$P/ns/pid")
kill_r=$("$probe" pidfd-kill --pid "$epid" --ns "$master_ns" --exe "$e_exe" --cmdline 'sleep 30' | sed -n 's/^kill=//p')
i=0
while :; do
	ins=$(api "http://127.0.0.1/exec/$eid/json")
	after_running=$(printf '%s' "$ins" | json_word Running)
	after_code=$(printf '%s' "$ins" | json_num ExitCode)
	[ "$after_running" != false ] || break
	i=$((i + 1))
	[ $i -le 50 ] || break
	sleep 0.1
done
{
	echo "exec_pid=$epid"
	echo "running=$running"
	echo "exe=$e_exe"
	echo "ns_pid=$e_ns"
	echo "cmdline=$e_cmd"
	echo "exec_path=$exec_path"
	echo "kill=$kill_r"
	echo "after_running=$after_running"
	echo "after_exit_code=$after_code"
} >"$W/exec-pid.body"
emit exec-pid.txt "curl --unix-socket $SOCK ExecCreate (Cmd sleep 30, User 0, WorkingDir /), ExecStart (Detach), ExecInspect; docker exec $cname sh -c readlink -f command -v sleep; probe pidfd-kill --pid $epid --ns $master_ns --exe $e_exe --cmdline sleep 30" "$W/exec-pid.body"

# The container's and the host's view of its mounts, and the host tree,
# from before step 5 to after step 8.
ctr_mountinfo() { docker exec "$cname" cat /proc/1/mountinfo | sha256sum | cut -d' ' -f1; }
host_mountinfo() { sha256sum <"/proc/$P/mountinfo" | cut -d' ' -f1; }
tree_hash() {
	(
		cd "$W/nginx/conf.d"
		find . | LC_ALL=C sort
		find . -type f -exec sha256sum {} + | LC_ALL=C sort
	) | sha256sum | cut -d' ' -f1
}
ctr_mi_before=$(ctr_mountinfo)
host_mi_before=$(host_mountinfo)
tree_before=$(tree_hash)

# 5. join.txt
"$probe" join --pid "$P" --joins 100 --busy 32 --port "$port" --marker "$marker" >"$W/join.body"
emit join.txt "probe join --pid $P --joins 100 --busy 32 --port $port --marker $marker" "$W/join.body"

# 6. confine.txt
"$probe" confine --pid "$P" --apparmor "$aa_profile" --sleep "$exec_path" >"$W/confine.body"
emit confine.txt "probe confine --pid $P --apparmor $aa_profile --sleep $exec_path" "$W/confine.body"
# 6a. confine-pdeathsig.txt: the negative control, which gates nothing. The
# same sequence on the same container, with both forks given
# SysProcAttr{Pdeathsig: SIGKILL}, the attribute the first run falsified:
# Go's forked child compares getppid() with its parent's PID before execve,
# and in the container's PID namespace getppid() is 0, so it kills itself.
# The liveness rule must reject this run (see README.md).
"$probe" confine --pid "$P" --apparmor "$aa_profile" --sleep "$exec_path" --neg-pdeathsig >"$W/confine-neg.body"
emit confine-pdeathsig.txt "probe confine --pid $P --apparmor $aa_profile --sleep $exec_path --neg-pdeathsig" "$W/confine-neg.body"

# 7. devino.txt
"$probe" devino --pid "$P" --host-dir "$W/nginx/conf.d" --ctr-dir /etc/nginx/conf.d >"$W/devino.body"
emit devino.txt "probe devino --pid $P --host-dir $W/nginx/conf.d --ctr-dir /etc/nginx/conf.d" "$W/devino.body"

# 8. tmpfs.txt
"$probe" tmpfs --pid "$P" --dir /etc/nginx/conf.d --marker "$marker" >"$W/tmpfs.body"
{
	echo "ctr_mountinfo_before=$ctr_mi_before"
	echo "ctr_mountinfo_after=$(ctr_mountinfo)"
	echo "host_mountinfo_before=$host_mi_before"
	echo "host_mountinfo_after=$(host_mountinfo)"
	echo "tree_before=$tree_before"
	echo "tree_after=$(tree_hash)"
} >>"$W/tmpfs.body"
emit tmpfs.txt "probe tmpfs --pid $P --dir /etc/nginx/conf.d --marker $marker; sha256sum of docker exec $cname cat /proc/1/mountinfo, of host /proc/$P/mountinfo and of the $W/nginx/conf.d tree" "$W/tmpfs.body"

say "done: the readbacks are in $out"
