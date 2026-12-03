# Contract spike readbacks (nginx-docker-runtime WI 1.4)

What a real official-image nginx container shows its host, recorded before
the work items that depend on it are written (review F5). Nothing here
ships. `dockerspike_test.go` (`TestDockerSpikeVerdicts`) parses the
readbacks, recomputes every verdict below by WI 1.4's rules, and fails when
a readback is missing, a provenance row differs from its file's header, a
README verdict differs from the recomputed one, an entry gate's assumption
is not `confirmed`, or the negative control does not bite.

**Result: D-13 holds on the real Engine with the revised fork.** These are
the readbacks of the re-run of the reopened WI 1.4 (architecture,
"Replanning (spike, WI 1.4)"). The first run (commit 59599cc) forked with
`SysProcAttr{Pdeathsig: SIGKILL}`. With `Pdeathsig` set, Go's forked child
calls `getppid()` before its `execve` and kills itself when the result is
not the parent's PID, which it records before the fork (go1.26.11
`src/syscall/exec_linux.go` lines 281-282 and 549-561,
https://github.com/golang/go/blob/go1.26.11/src/syscall/exec_linux.go#L549).
A child born in the container's PID namespace reads 0, so it never reached
its exec. The re-run forks the stand-in and the image's `nginx -t` with
`runNginxChild`'s revised attributes (Data Flow 6 step 4.11: `Dir "/"`,
`Env nginxEnv()`, `Files` 0, 1 and 2, and no `Sys`). Every verdict is
`confirmed`, A-46 and A-48 included:

- the stand-in is live when read (`stand_state=R (running)`,
  `stand_exe=/usr/bin/sleep`, the `exec_path`), in the container's PID and
  IPC namespaces and cgroup, with the master's capability set
  (`a80425fb`) as bounding, permitted and effective set, `NoNewPrivs: 1`,
  `Seccomp: 2`, the label `docker-default (enforce)`, only the container's
  PIDs in its `/proc` and `EROFS` on `core_pattern`;
- it is in the probe's process group by its host-namespace number
  (`probe_pgrp` equals `stand_pgrp`), so the helper's `kill(-pgid)` reaches
  a fork into the container's PID namespace (A-48);
- the image's own `nginx -t` exits 0, "test is successful".

So every entry gate holds: WI 2.3 and WI 4.1 (A-7, A-9), WI 5.1 (A-1, A-3,
A-43) and WI 5.2 (A-48 included) may start.

The negative control `confine-pdeathsig.txt` is the same confinement on
the same container, made right after `confine.txt` by `probe confine
--neg-pdeathsig`, with both forks given the falsified `Pdeathsig`. It gates
nothing. It reproduces the first run's outcome (`stand_state=Z (zombie)`,
`stand_exe=ENOENT`, `nginx_t_exit=137` with no output), and the liveness
rule rejects it: it is the only real-Engine evidence that the rule bites,
because no shipped code has the attribute.

## The host

`real-host`: an Ubuntu 24.04 LTS aarch64 VM (Lima-based) on the macOS dev
host, kernel 6.8, cgroup v2, AppArmor enabled, with a rootful
Docker Engine 29.2 (containerd v2.2, runc 1.3, `overlayfs`,
SecurityOptions `apparmor`, `seccomp` builtin and `cgroupns`, no `rootless`
or `userns`). The image is the official `nginx:1.30.8` (Debian, usrmerged),
digest below. The committed readbacks are this run's.

Note on `tmpfs.txt`: it records the probe's tmpfs step, which mounts the
copy by path (`mount(2)` on the opened directory's `/proc/self/fd` path).
The shipped code (`mountShadowTmpfs`) instead creates the tmpfs detached and
attaches it with `fsopen`, `fsmount` and `move_mount`, so this readback
evidences the earlier path-based approach, not the shipped mechanism. The
probe was left unchanged.

`test/harness/run.sh spike` (host kind `harness-nested`) was also run on
the same date, against the harness container's nested Engine (Engine
29.1, containerd 2.2, runc 1.4, the same kernel, AppArmor enabled but
no profile on the container). It ran `spike.sh --yes --host-kind
harness-nested --out /harness/out/spike` and gave the same result: a live
stand-in (`stand_state=R (running)`, `stand_exe=/usr/bin/sleep`),
`stand_pgrp` equal to `probe_pgrp`, `nginx_t_exit=0`, and every other
confirmed verdict as here, with A-46 `not-exercised` (no profile); its
negative control was a zombie with `nginx_t_exit=137`. Its readbacks were
not committed: the real-host run is the recommended one.

## How the readbacks were made

`spike.sh --yes --host-kind real-host --out DIR`, as root on the host, with
the probe built by `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build
-trimpath` from `probe/` and named by `SPIKE_PROBE`. In order:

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
   image's `nginx -t` forked with `runNginxChild`'s attributes (no `Sys`),
   and the filter's denials on a sacrificial thread. Liveness first:
   `stand_state` and `stand_exe` record whether the stand-in was a live
   exec of `exec_path` when it was read. Then `probe_pgrp` (the probe's
   `getpgrp()`) and `stand_pgrp` (field 5 of the stand-in's host
   `/proc/<pid>/stat`).
   6a. `confine-pdeathsig.txt`: `probe confine --neg-pdeathsig`, the
   negative control, whose first body line is `neg=pdeathsig`.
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
keys the placeholder. Versions, the image digest, PIDs, process-group
numbers, namespace inode numbers, the random marker port and the random
marker are kept: they mean nothing outside the run.

`TestDockerSpikeScrub` checks the directory with WI 1.4's narrowed rules:
an email needs a dotted domain; `golang.org` (the probe's import path) is
allowed; in a `.go` file the hostname scan reads only literals and
comments; a 64-hex string is allowed only as the placeholder, after
`sha256:`, and as a `tmpfs.txt` hash value; the loopback hostname is
refused anywhere, and so is the scanning machine's own hostname, except a hostname
shorter than 6 characters (it cannot be told from common words) or a 12-hex
container default (N-22).

## Provenance

| File | Host kind | Kernel | Engine | runc | Image digest | Command | Date |
|---|---|---|---|---|---|---|---|
| `env.txt` | real-host | 6.8 | 29.2 | 1.3 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `uname -r; docker version; docker info; docker image inspect nginx:1.30.8` | 2026-12-01 |
| `proc-master.txt` | real-host | 6.8 | 29.2 | 1.3 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `readlink, tr, awk and cat of host /proc/4242; docker inspect nginx` | 2026-12-01 |
| `exec-pid.txt` | real-host | 6.8 | 29.2 | 1.3 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `curl --unix-socket /var/run/docker.sock ExecCreate (Cmd sleep 30, User 0, WorkingDir /), ExecStart (Detach), ExecInspect; docker exec nginx sh -c readlink -f command -v sleep; probe pidfd-kill --pid 4243 --ns pid:[4026539001] --exe /usr/bin/sleep --cmdline sleep 30` | 2026-12-01 |
| `join.txt` | real-host | 6.8 | 29.2 | 1.3 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `probe join --pid 4242 --joins 100 --busy 32 --port 23576 --marker adb0a092f7223f3ad22803b6f5090b61` | 2026-12-01 |
| `confine.txt` | real-host | 6.8 | 29.2 | 1.3 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `probe confine --pid 4242 --apparmor docker-default --sleep /usr/bin/sleep` | 2026-12-01 |
| `devino.txt` | real-host | 6.8 | 29.2 | 1.3 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `probe devino --pid 4242 --host-dir /srv/nginx/nginx/conf.d --ctr-dir /etc/nginx/conf.d` | 2026-12-01 |
| `tmpfs.txt` | real-host | 6.8 | 29.2 | 1.3 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `probe tmpfs --pid 4242 --dir /etc/nginx/conf.d --marker adb0a092f7223f3ad22803b6f5090b61; sha256sum of docker exec nginx cat /proc/1/mountinfo, of host /proc/4242/mountinfo and of the /srv/nginx/nginx/conf.d tree` | 2026-12-01 |
| `confine-pdeathsig.txt` | real-host | 6.8 | 29.2 | 1.3 | `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9` | `probe confine --pid 4242 --apparmor docker-default --sleep /usr/bin/sleep --neg-pdeathsig` | 2026-12-01 |

## Verdicts

| Assumption | Readback | Expected | Observed | Verdict |
|---|---|---|---|---|
| A-1 | `join.txt` | 100 of 100 joins with every check true; the host refuses the marker port | `ok`, `hostname_ok`, `osrelease_ok`, `http_ok` 100; `host_http=refused`; no error | confirmed |
| A-3 | `confine.txt` | `pre_readlink_self=ENOENT`, `setup_readlink_self=ok`, `nginx_t_exit=0` | ENOENT, ok and 0 | confirmed |
| A-4 | `confine.txt`, `tmpfs.txt` | setup procfs mounted and detached; mountinfo hashes unchanged | `setup_proc=ok`, `setup_detach=ok`, both pairs equal | confirmed |
| A-5 | `confine.txt`, `proc-master.txt` | a live stand-in with the master's `CapBnd` as bounding, permitted and effective set, inheritable and ambient 0, `no_new_privs` | live; `a80425fb` three times, 0 and 0, NoNewPrivs 1 | confirmed |
| A-7 | `proc-master.txt`, `exec-pid.txt` | master exe `/usr/sbin/nginx`; exec exe equals `exec_path` | `/usr/sbin/nginx`; `/usr/bin/sleep` equals `exec_path` | confirmed |
| A-9 | `exec-pid.txt`, `proc-master.txt` | ExecInspect `Pid` is a host PID in the container's PID namespace; the pidfd kill gives 137 | `ns_pid` is the master's, `cmdline=sleep 30`, `kill=ok`, exit 137 | confirmed |
| A-27 | `devino.txt` | equal `(st_dev, st_ino)` | equal | confirmed |
| A-28 | `tmpfs.txt` | `TMPFS_MAGIC`; the old fd lists the original entries and reads the marker; nothing else changed | `0x1021994`, `default.conf,extra,nexus-spike-marker.conf`, `marker=ok`, hashes equal | confirmed |
| A-40 | `confine.txt` | a live stand-in whose `/proc` lists exactly the container's PIDs; `core_pattern` `EROFS`; a private mount namespace | `stand_proc_pids` equals `ctr_pids` and holds `stand_ctr_pid`; `EROFS`; `stand_ns_mnt` is not the master's | confirmed |
| A-41 | `confine.txt` | the image's `nginx -t` exits 0, "test is successful" | `nginx_t_exit=0`, "test is successful" | confirmed |
| A-43 | `join.txt`, `confine.txt` | `ipcns_ok` and `pidns_ok` 100; the stand-in's `ns/pid` and `ns/ipc` are the master's | 100 and 100; both equal | confirmed |
| A-44 | `confine.txt` | a live stand-in: the fork under the filter reaches its exec; `go_version` is the module's toolchain | `stand_state=R (running)`, `stand_exe=/usr/bin/sleep`, `go1.26.11` | confirmed |
| A-45 | `confine.txt`, `proc-master.txt` | cgroup entered and matched; the stand-in in the master's cgroup; a host block node opens outside, `EPERM` inside | `ok`, `true`, equal cgroup, `blk_open_outside=ok`, `blk_open_inside=EPERM` | confirmed |
| A-46 | `confine.txt`, `proc-master.txt`, `env.txt` | AppArmor `Y` and `docker-default`: a live stand-in whose label is the master's | `stand_apparmor=docker-default (enforce)`, the master's | confirmed |
| A-47 | `confine.txt` | `filter=ok`, `Seccomp: 2`, keyctl, unshare(CLONE_NEWUSER) and personality `EPERM`, clone3 `ENOSYS`, `nginx_t_exit=0` | every check as expected | confirmed |
| A-48 | `confine.txt` | `probe_pgrp` a positive integer and `stand_pgrp` equal to it | equal | confirmed |

Gates (architecture, "Entry gates from the contract spike"): WI 2.3 and
WI 4.1 (A-7, A-9), WI 5.1 (A-1, A-3, A-43) and WI 5.2 (A-1, A-3, A-4, A-5,
A-27, A-28, A-40, A-41, A-43 to A-48) may start.

## Negative control: the fork with Pdeathsig

`confine-pdeathsig.txt`'s body put in place of `confine.txt`'s and the same
rules applied. `dockerspike_test.go` recomputes this table and requires
these verdicts; it gates nothing. A-48 has no row: a zombie keeps its
process group (`stand_pgrp` equals `probe_pgrp` here too), so the control
cannot falsify it.

| Negative control | Readback | Observed | Verdict |
|---|---|---|---|
| A-3 | `confine-pdeathsig.txt` | `nginx_t_exit=137`, no output: the forked nginx killed itself before its exec | falsified |
| A-5 | `confine-pdeathsig.txt` | `stand_state=Z (zombie)`, `stand_exe=ENOENT`: did not reach its execve | falsified |
| A-40 | `confine-pdeathsig.txt` | a zombie; `stand_proc_pids`, `stand_core_pattern_wronly` and `stand_ns_mnt` `ENOENT` | falsified |
| A-41 | `confine-pdeathsig.txt` | `nginx_t_exit=137`, no output | falsified |
| A-43 | `confine-pdeathsig.txt` | `stand_ns_ipc=ENOENT` (a zombie) | falsified |
| A-44 | `confine-pdeathsig.txt` | `stand_pid` set, but `stand_state=Z (zombie)`, `stand_exe=ENOENT` | falsified |
| A-45 | `confine-pdeathsig.txt` | the cgroup and device results of `confine.txt`: the entry happens before the fork | confirmed |
| A-46 | `confine-pdeathsig.txt` | `stand_apparmor=unconfined`: the exec that applies the label never happened | falsified |
| A-47 | `confine-pdeathsig.txt` | the filter's checks as expected, but `nginx_t_exit=137` | falsified |
