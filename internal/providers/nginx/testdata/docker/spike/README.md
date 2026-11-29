# Contract spike readbacks (nginx-docker-runtime WI 1.4)

What a real official-image nginx container shows its host, recorded once
before the work items that depend on it are written (review F5). Nothing
here ships. `dockerspike_test.go` (`TestDockerSpikeVerdicts`) parses the
readbacks, recomputes every verdict below by WI 1.4's rules, and fails when
a readback is missing, a provenance row differs from its file's header, a
README verdict differs from the recomputed one, or an entry gate's
assumption is not `confirmed`.

**Result: the spike falsifies D-13's fork as specified.** The shadow
child's `runNginxChild` forks with `SysProcAttr{Pdeathsig: SIGKILL}`
(architecture, Data Flow 6 step 4.11). With `Pdeathsig` set, Go's forked
child calls `getppid()` before its `execve` and kills itself with the
death signal when the result is not the parent's PID, which it records
with `getpid()` before the fork (go1.26.11 `src/syscall/exec_linux.go`
lines 281-282 and 549-561,
https://github.com/golang/go/blob/go1.26.11/src/syscall/exec_linux.go#L549).
After the PID-namespace join the child is born in the container's PID
namespace, where its parent, a host-namespace process, has no PID:
`getppid()` returns 0. So the child kills itself with SIGKILL before it
execs. `ForkExec` still returns its PID, because the exec-error pipe closes
with nothing written. On the real Engine the stand-in is a zombie when the
probe reads it (`stand_state=Z (zombie)`, `stand_exe=ENOENT`), and the
image's own `nginx -t` "exits" 137 with no output. A-3, A-5, A-40, A-41,
A-43, A-44, A-46 and A-47 are therefore `falsified`, so WI 5.1 and WI 5.2
may not start until the architect revises Data Flow 6 step 4.11. WI 2.3
and WI 4.1 (A-7, A-9) are not affected.

The diagnostic run `confine-no-pdeathsig.txt` is the same sequence, on the
same container and thread, with the fork made without `Pdeathsig`. It gates
nothing, but it shows that every other part of D-13 holds on the real
Engine: a live stand-in in the container's PID and IPC namespaces and
cgroup, the master's capability set with `no_new_privs`, `Seccomp: 2`, the
container's AppArmor label, only the container's PIDs in its `/proc`,
`EROFS` on `core_pattern`, and `nginx -t` exiting 0 ("test is successful").

## The host

`real-host`: an Ubuntu 24.04.4 LTS aarch64 VM (Lima-based) on the macOS dev
host, kernel 6.8.0-100-generic, cgroup v2, AppArmor enabled, with a rootful
Docker Engine 29.2.1 (containerd v2.2.1, runc 1.3.4, `overlayfs`,
SecurityOptions `apparmor`, `seccomp` builtin and `cgroupns`, no `rootless`
or `userns`). It is the same Engine the T1 harness runs on. The image is
the official `nginx:1.30.8` (Debian, usrmerged), digest below.

`test/harness/run.sh spike` (host kind `harness-nested`) was also run on
the same date, against the harness container's nested Engine (Engine
29.1.3, runc 1.4.0, no AppArmor profile on the container). It gave the same
result: `nginx_t_exit=137` and a zombie stand-in with `Pdeathsig`, and
`nginx_t_exit=0` with a live stand-in without it. Its readbacks were not
committed: the real-host run is the recommended one.

## How the readbacks were made

`spike.sh --yes --out DIR`, as root on the host, with the probe built by
`CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath` from `probe/`.
In order:

1. `env.txt`: versions, storage driver, cgroup version, SecurityOptions,
   `/sys/module/apparmor/parameters/enabled` and the image's repo digest.
2. A marker port in 20000 to 29999 that the host refuses (`probe
   hostdial`), a work directory seeded from the image's `/etc/nginx` with
   `docker create` and `docker cp`, a marker site on `127.0.0.1:<port>` and
   `extra/marker`, then one container, `--restart no`, with the work
   directory on `/etc/nginx` and `extra` on `/etc/nginx/conf.d/extra`
   (read-only). No `-e` flag.
3. `proc-master.txt`: the master's host `/proc` and the inspect's
   `AppArmorProfile` and `ProcessLabel`.
4. `exec-pid.txt`: `sleep 30` exec'd over the raw API, its host `/proc`,
   `exec_path` by `readlink -f "$(command -v sleep)"` in the container
   (review F30), `probe pidfd-kill`, and `ExecInspect` after it.
5. `join.txt`: `probe join`, 100 locked-thread joins of mnt, net, uts, ipc
   and pid under 32 allocating goroutines, with the marker dial on the
   joined thread and a host-namespace dial first as the negative control.
6. `confine.txt`: `probe confine`, Data Flow 6 steps 4.2, 4.3, 4.5 and 4.7
   to 4.11 on one locked thread, the stand-in (the image's `sleep`) and the
   image's `nginx -t` forked with `runNginxChild`'s attributes, and the
   filter's denials on a sacrificial thread. `stand_state` and `stand_exe`
   (beyond the format's keys) record whether the stand-in was a live exec of
   `exec_path` when it was read; the verdicts that read the exec'd process
   require it. `confine-no-pdeathsig.txt` (diagnostic) follows.
7. `devino.txt`: `probe devino`.
8. `tmpfs.txt`: `probe tmpfs`, and the sha256 of the container's
   `/proc/1/mountinfo`, of the host's `/proc/<pid>/mountinfo` and of the
   `conf.d` tree, from before step 5 to after step 8.
9. `docker rm -f` and `rm -rf` of the work directory. Afterwards no
   `nexus-spike-*` container and no work directory were left.

Each readback was scrubbed before it was written (CON-1): the work
directory reads `/srv/nginx`, the container ID the placeholder
`0123456789abcdef` x 4, its 12-hex prefix the hostname `0123456789ab`, the
container name `nginx`, and every 64-hex string in the cgroup and AppArmor
keys the placeholder. Versions, the image digest, PIDs, namespace inode
numbers, the random marker port and the random marker are kept.

## Provenance

| File | Host kind | Kernel | Engine | runc | Image digest | Command | Date |
|---|---|---|---|---|---|---|---|
| `env.txt` | real-host | 6.8.0-100-generic | 29.2.1 | 1.3.4 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `uname -r; docker version; docker info; docker image inspect nginx:1.30.8` | 2026-11-29 |
| `proc-master.txt` | real-host | 6.8.0-100-generic | 29.2.1 | 1.3.4 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `readlink, tr, awk and cat of host /proc/9918; docker inspect nginx` | 2026-11-29 |
| `exec-pid.txt` | real-host | 6.8.0-100-generic | 29.2.1 | 1.3.4 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `curl --unix-socket /var/run/docker.sock ExecCreate (Cmd sleep 30, User 0, WorkingDir /), ExecStart (Detach), ExecInspect; docker exec nginx sh -c readlink -f command -v sleep; probe pidfd-kill --pid 10063 --ns pid:[4026532383] --exe /usr/bin/sleep --cmdline sleep 30` | 2026-11-29 |
| `join.txt` | real-host | 6.8.0-100-generic | 29.2.1 | 1.3.4 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `probe join --pid 9918 --joins 100 --busy 32 --port 24483 --marker be14909a84bddd2f72bbfeac2fad5ed4` | 2026-11-29 |
| `confine.txt` | real-host | 6.8.0-100-generic | 29.2.1 | 1.3.4 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `probe confine --pid 9918 --apparmor docker-default --sleep /usr/bin/sleep` | 2026-11-29 |
| `devino.txt` | real-host | 6.8.0-100-generic | 29.2.1 | 1.3.4 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `probe devino --pid 9918 --host-dir /srv/nginx/nginx/conf.d --ctr-dir /etc/nginx/conf.d` | 2026-11-29 |
| `tmpfs.txt` | real-host | 6.8.0-100-generic | 29.2.1 | 1.3.4 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `probe tmpfs --pid 9918 --dir /etc/nginx/conf.d --marker be14909a84bddd2f72bbfeac2fad5ed4; sha256sum of docker exec nginx cat /proc/1/mountinfo, of host /proc/9918/mountinfo and of the /srv/nginx/nginx/conf.d tree` | 2026-11-29 |
| `confine-no-pdeathsig.txt` | real-host | 6.8.0-100-generic | 29.2.1 | 1.3.4 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `probe confine --pid 9918 --apparmor docker-default --sleep /usr/bin/sleep --diag-no-pdeathsig` | 2026-11-29 |

## Verdicts

| Assumption | Readback | Expected | Observed | Verdict |
|---|---|---|---|---|
| A-1 | `join.txt` | 100 of 100 joins with every check true; the host refuses the marker port | `ok`, `hostname_ok`, `osrelease_ok`, `http_ok` 100; `host_http=refused`; no error | confirmed |
| A-3 | `confine.txt` | `pre_readlink_self=ENOENT`, `setup_readlink_self=ok`, `nginx_t_exit=0` | ENOENT and ok, but `nginx_t_exit=137`: the forked nginx killed itself before its exec (`Pdeathsig`) | falsified |
| A-4 | `confine.txt`, `tmpfs.txt` | setup procfs mounted and detached; mountinfo hashes unchanged | `setup_proc=ok`, `setup_detach=ok`, both pairs equal | confirmed |
| A-5 | `confine.txt`, `proc-master.txt` | a live stand-in with the master's `CapBnd` as bounding, permitted and effective set, inheritable and ambient 0, `no_new_privs` | the sets match `a80425fb` with NoNewPrivs 1, but read from a zombie that never exec'd | falsified |
| A-7 | `proc-master.txt`, `exec-pid.txt` | master exe `/usr/sbin/nginx`; exec exe equals `exec_path` | `/usr/sbin/nginx`; `/usr/bin/sleep` equals `exec_path` | confirmed |
| A-9 | `exec-pid.txt`, `proc-master.txt` | ExecInspect `Pid` is a host PID in the container's PID namespace; the pidfd kill gives 137 | `ns_pid` is the master's, `cmdline=sleep 30`, `kill=ok`, exit 137 | confirmed |
| A-27 | `devino.txt` | equal `(st_dev, st_ino)` | equal | confirmed |
| A-28 | `tmpfs.txt` | `TMPFS_MAGIC`; the old fd lists the original entries and reads the marker; nothing else changed | `0x1021994`, `default.conf,extra,nexus-spike-marker.conf`, `marker=ok`, hashes equal | confirmed |
| A-40 | `confine.txt` | the stand-in's `/proc` lists exactly the container's PIDs; `core_pattern` `EROFS`; a private mount namespace | `stand_proc_pids`, `stand_core_pattern_wronly` and `stand_ns_mnt` all `ENOENT`: the stand-in is a zombie | falsified |
| A-41 | `confine.txt` | the image's `nginx -t` exits 0, "test is successful" | `nginx_t_exit=137`, no output | falsified |
| A-43 | `join.txt`, `confine.txt` | `ipcns_ok` and `pidns_ok` 100; the stand-in's `ns/pid` and `ns/ipc` are the master's | 100 and 100; `stand_ns_pid` is the master's but `stand_ns_ipc=ENOENT` (zombie) | falsified |
| A-44 | `confine.txt` | the fork under the filter reaches its exec; `go_version` is the module's toolchain | `stand_pid` set and `go1.26.11`, but `stand_state=Z (zombie)`, `stand_exe=ENOENT` | falsified |
| A-45 | `confine.txt`, `proc-master.txt` | cgroup entered and matched; the stand-in in the master's cgroup; a host block node opens outside, `EPERM` inside | `ok`, `true`, equal cgroup, `blk_open_outside=ok`, `blk_open_inside=EPERM` | confirmed |
| A-46 | `confine.txt`, `proc-master.txt`, `env.txt` | AppArmor `Y` and `docker-default`: the stand-in's label is the master's | `stand_apparmor=unconfined` against `docker-default (enforce)`: the exec that applies the label never happened | falsified |
| A-47 | `confine.txt` | `filter=ok`, `Seccomp: 2`, keyctl, unshare(CLONE_NEWUSER) and personality `EPERM`, clone3 `ENOSYS`, `nginx_t_exit=0` | every filter check as expected, but `nginx_t_exit=137` | falsified |

Gates (architecture, "Entry gates from the contract spike"): WI 2.3 and
WI 4.1 (A-7, A-9) may start. WI 5.1 (A-1, A-3, A-43) and WI 5.2 may not.

## Diagnostic: the fork without Pdeathsig

`confine-no-pdeathsig.txt`'s body put in place of `confine.txt`'s and the
same rules applied. `dockerspike_test.go` recomputes this table too; it
gates nothing.

| Diagnostic | Readback | Observed | Verdict |
|---|---|---|---|
| A-3 | `confine-no-pdeathsig.txt` | `pre_readlink_self=ENOENT`, `setup_readlink_self=ok`, `nginx_t_exit=0` | confirmed |
| A-5 | `confine-no-pdeathsig.txt` | a live stand-in: bounding, permitted and effective `a80425fb`, inheritable and ambient 0, NoNewPrivs 1 | confirmed |
| A-40 | `confine-no-pdeathsig.txt` | `stand_proc_pids` equals `ctr_pids` and holds the stand-in; `EROFS`; a private mount namespace | confirmed |
| A-41 | `confine-no-pdeathsig.txt` | `nginx_t_exit=0`, "test is successful" | confirmed |
| A-43 | `confine-no-pdeathsig.txt` | the stand-in's `ns/pid` and `ns/ipc` are the master's | confirmed |
| A-44 | `confine-no-pdeathsig.txt` | the stand-in is a live exec of `/usr/bin/sleep` under the filter | confirmed |
| A-45 | `confine-no-pdeathsig.txt` | the cgroup and device results of `confine.txt` | confirmed |
| A-46 | `confine-no-pdeathsig.txt` | `stand_apparmor=docker-default (enforce)`, the master's label | confirmed |
| A-47 | `confine-no-pdeathsig.txt` | `Seccomp: 2`, every denial as expected, `nginx_t_exit=0` | confirmed |
