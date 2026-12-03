# nginx

The `nginx` provider manages the host's packaged nginx service and the site
configuration files in one include directory. It can report nginx's state,
test the configuration, start, stop, restart and reload nginx, list and read
sites, enable and disable a site, and add or update a site's configuration
text. Every change is tested with `nginx -t` and rolled back if the test or
the reload fails.

It does not edit `nginx.conf` or any other include directory, does not
delete a file, does not dump the full configuration (`nginx -T`), and does
not parse directives: `nginx -t` alone decides whether a configuration is
valid. The service name and the include directory come only from
`/etc/nexus/nexusd.yaml`, and the nginx binary is fixed at `/usr/sbin/nginx`;
none of them comes from a request.

It can also manage nginx run as one standalone Docker container, with
`runtime: docker`; see [Running nginx in Docker](#running-nginx-in-docker).
Each requirement and setting below says whether it applies to the host
runtime, the docker runtime or both.

Read [Security](#security) before giving anyone `nginx:config`: it is
potentially root-equivalent.

## Requirements

- (host) nginx from the distribution's package, with its binary at
  `/usr/sbin/nginx`. The path is fixed; there is no setting for it.
- (host) The service known to the init system: `nginx.service` on systemd,
  `/etc/init.d/nginx` on OpenRC (Alpine).
- (docker) A rootful Docker Engine answering on the Unix socket
  `providers.docker.socket` (default `/run/docker.sock`), without
  user-namespace remapping, and an existing container named by
  `container.name` that bind-mounts the include directory, with nginx as
  its main process. See [Running nginx in Docker](#running-nginx-in-docker).
- (docker) Linux 5.3 or later, for `pidfd_open`: a reload, and an enable,
  disable or write that reloads, sends nginx's `SIGHUP` only by pidfd. See
  [Reload with `runtime: docker`](#reload-with-runtime-docker). The
  shadow test also pins the container's main process by pidfd and needs the
  new mount API (Linux 5.2 or later), and refuses without them; see [Shadow tests with `runtime: docker`](#shadow-tests-with-runtime-docker).
- (both) The include directory, a real directory and not a symlink to one, owned
  by root and not writable by its group or by others. Whoever can change it
  can swap what the root helper checked for something else, so a directory
  such as a deploy user's is reported `unavailable` (reads included), naming
  the path and the fix (`chown root`, `chmod go-w`). The check is repeated
  on the directory every read and every operation opens, so a directory
  that was made group-writable or given to another user after nexusd
  started is refused at once (`dependency-unavailable`, nothing changed)
  and not only at the next capability check.
- (both) Detached operations available on the host, because every change
  runs as one.

When one of these is missing the provider reports `unavailable` in
`nexus capability get`, with the reason, and its operations answer
`capability-unavailable`.

`nexusd` also runs as root, as installed. The provider does not check this
up front, but the shadow test (used for whatIf and for writes to disabled
sites) needs root to make its private mount namespace, and with
`runtime: docker` to join the container's namespaces; without it those
operations fail with `dependency-unavailable`. The check is repeated on each call, so installing
nginx after `nexusd` started is noticed without a restart.

## Configuration

The `providers.nginx` section of `/etc/nexus/nexusd.yaml`:

| Key | Default | Runtime | Meaning |
| --- | --- | --- | --- |
| `enabled` | `false` | both | Turns the provider on |
| `runtime` | `host` | both | `host`: nginx is the init system's service. `docker`: nginx runs in one container, managed through the Docker Engine |
| `includeDir` | `""` | both | The include directory, an absolute path on the host. Empty means the distribution's: `/etc/nginx/http.d` on Alpine, `/etc/nginx/conf.d` on every other distribution, including Debian and Ubuntu. Required with `runtime: docker`, where it is the host side of the bind mount |
| `includeSuffix` | `.conf` | both | The suffix the include glob matches: a dot, then letters or digits |
| `disabledSuffix` | `.disabled` | both | Appended to disable a site: a dot, then letters or digits, and must not end in `includeSuffix` |
| `service` | `nginx` | host | The init system's service name. Not used with `runtime: docker`, where the service is the container's name |
| `testTimeout` | `30s` | both | Bound on one `nginx -t` |
| `stateTimeout` | `30s` | both | How long start, stop or restart may take to reach the commanded state. With `runtime: docker`, use at least `2s` |
| `reloadVerifyTimeout` | `15s` | both | How long nginx may take to show it loaded a new configuration after a reload |
| `maxConfigBytes` | `262144` (256 KiB) | both | The largest site file read or written; at most `limits.maxBodyBytes` (default 1 MiB) |
| `container.name` | `""` | docker | The nginx container's name or ID. Required with `runtime: docker` |
| `container.includeDir` | `""` | docker | Where `includeDir` is bind-mounted inside the container: an absolute, clean path. Required with `runtime: docker` |
| `container.nginx` | `/usr/sbin/nginx` | docker | The nginx binary inside the container: an absolute, clean path |

The `container` keys are read, and checked, only with `runtime: docker`,
and `service` only with `runtime: host`. With `runtime: docker` the Docker
Engine's socket is the docker provider's `providers.docker.socket`, read
whether or not that provider is enabled.

Only the distribution decides the default `includeDir`, not the init
system: Debian booted with OpenRC still uses `/etc/nginx/conf.d`. The
resolved directory is shown by `nexus nginx get` and is never written back
to the file. `nexusd validate-config` checks every rule above.

Enable the provider, then apply it with a reload:

```yaml
providers:
  nginx:
    enabled: true
```

```sh
sudo nexusd validate-config
sudo rc-service nexusd reload        # Alpine; on Ubuntu: sudo systemctl reload nexusd
sudo nexusd token create --name web --scope nginx:read --scope nginx:write
```

## The include line is your job

`nexusd` never reads `nginx.conf`. It must already contain, inside its
`http` block, an `include` of the include directory with the suffix glob:

```nginx
include /etc/nginx/http.d/*.conf;    # Alpine, with the defaults
include /etc/nginx/conf.d/*.conf;    # Debian and Ubuntu, with the defaults
```

The distributions' packaged `nginx.conf` already has this line. The
provider does not check it (ASM-12): if the include directory is not
included, writes pass `nginx -t` and succeed, but nginx never serves them.
Check it once by hand, for example with
`grep -n include /etc/nginx/nginx.conf`.

`nginx.conf`, other include directories, modules, `snippets` and TLS
material stay yours to maintain. Debian's `sites-available` and
`sites-enabled` symlink layout is not supported.

## Sites, names and the rename model

A site named `NAME` is one file in the include directory:

| State | File | Example on Alpine |
| --- | --- | --- |
| Enabled | `NAME` + `includeSuffix` | `/etc/nginx/http.d/example.com.conf` |
| Disabled | `NAME` + `includeSuffix` + `disabledSuffix` | `/etc/nginx/http.d/example.com.conf.disabled` |

Disabling renames `example.com.conf` to `example.com.conf.disabled`, which
the include glob does not match; enabling renames it back. The rename is in
place, so the content, owner and mode stay exactly as they were, and an
existing name is never replaced. No operation ever deletes a file.

A site name starts with a letter or digit, holds only letters, digits,
`.`, `_` and `-`, is at most 128 characters, contains no `..`, and does not
end in `includeSuffix` or `disabledSuffix`: the site of `example.com.conf`
is `example.com`. Any other name is refused with `validation-failed`.

Only files ending in `includeSuffix`, or in `includeSuffix` plus
`disabledSuffix`, are sites. Hidden files (a leading `.`) and every other
file are not listed, which keeps the temporary files a write makes out of
the list and out of nginx's include glob.

### Managed and unmanaged entries

The list shows every site, but Nexus changes, and reads the text of, only
**managed** sites: a regular file owned by root, with no other hard link,
under a valid name, with no counterpart in the other state. Every other entry is listed with
`managed: false` and an `unmanagedReason`:

| `unmanagedReason` | Meaning |
| --- | --- |
| `invalid-name` | The file's name gives a site name that breaks the name rule |
| `conflict` | Both the enabled and the disabled file exist |
| `symlink` | The entry is a symbolic link, dangling or not. It is never followed |
| `not-regular` | A directory, FIFO, socket or device, or a regular file with another hard link |
| `not-root-owned` | A regular file owned by another user |

Enable, disable, add, update and reading the content refuse an unmanaged
site with `nginx-config-unmanaged` (422), naming the file and the reason,
and change nothing. Nexus does not repair ownership or replace symlinks:
fix the entry by hand (`chown root`, or replace the symlink with the file)
and it becomes managed.

A **conflict** means `example.com.conf` and `example.com.conf.disabled`
both exist. The site is listed with `conflict: true` and the properties of
the enabled file, which is the one nginx reads. Every change to it is
refused until you remove or rename one of the two by hand.

A file larger than `maxConfigBytes` is listed with `sha256: null`, and its
content can be neither read nor written through Nexus.

## Operations

| Operation | CLI | MCP tool | Scope |
| --- | --- | --- | --- |
| Status | `nexus nginx get` | `get_nginx_status` | `nginx:read` |
| Test the configuration | `nexus nginxconfig test` | `test_nginx_config` | `nginx:read` |
| Start | `nexus nginx start` | `start_nginx` | `nginx:write` |
| Stop | `nexus nginx stop` | `stop_nginx` | `nginx:write` |
| Restart | `nexus nginx restart` | `restart_nginx` | `nginx:write` |
| Reload | `nexus nginx reload` | `reload_nginx` | `nginx:write` |
| List sites | `nexus nginxsite get` | `list_nginx_sites` | `nginx:read` |
| Get a site | `nexus nginxsite get NAME` | `get_nginx_site` | `nginx:read` |
| Read a site's text | `nexus nginxsitecontent get NAME` | `get_nginx_site_content` | `nginx:read` |
| Enable a site | `nexus nginxsite start NAME` | `enable_nginx_site` | `nginx:write` |
| Disable a site | `nexus nginxsite stop NAME` | `disable_nginx_site` | `nginx:write` |
| Add a site | `nexus nginxsite add NAME --content TEXT` | `add_nginx_site` | `nginx:config` |
| Write a site | `nexus nginxsite update NAME --content TEXT` | `update_nginx_site` | `nginx:config` |

The [CLI reference](cli/nexus_nginx.md) and the
[API reference](api.md#provider-nginx) give every flag, field and result.
Stop and disable take sites offline, so the CLI asks for confirmation, or
`--yes` without a terminal; the others run without a prompt.

The reads (status, list, get, content) answer at once. Everything else is
long-running: it answers with an operation ID and runs detached from
`nexusd`, as a `nexus-op-<id>` systemd unit or, on OpenRC, a supervised
process, so it survives a restart of `nexusd`. Detached nginx operations,
including the configuration test and `whatIf` writes, run one at a time in
the order they were submitted, because nginx's files and service are one
resource. A queued operation can be canceled; a running one cannot. With
the default timeouts, one is stopped after at most 240 s.

### Start, stop, restart and reload

- **Start** leaves a running nginx alone (`changed: false`, no test).
  Otherwise it runs `nginx -t`, starts nginx through the init system, and
  succeeds once nginx is seen running within `stateTimeout`.
- **Stop** stops nginx and succeeds once it is seen stopped. Every site
  goes offline. A stopped nginx succeeds with `changed: false`. A failed
  nginx (systemd leaves a failed unit `failed` after `systemctl stop`) has no
  main process and counts as stopped, with `changed: false`.
- **Restart** runs `nginx -t` first, so an invalid configuration never
  takes a running nginx down. From any state, stopped included, it ends
  with nginx running.
- **Reload** never starts nginx: a stopped nginx is refused with
  `nginx-not-running` before any operation exists. It runs `nginx -t`, then
  the init system's reload (with `runtime: docker`, a `SIGHUP` to the
  container's nginx master; see
  [Reload with `runtime: docker`](#reload-with-runtime-docker)), then
  [verifies](#reload-verification) that nginx applied it.

An invalid configuration fails `nginx-config-invalid` with nothing changed,
and `testOutput` holds `nginx -t`'s output.

### Enable and disable

Enable and disable rename the file, run `nginx -t` on the live
configuration and, when nginx is running, reload and verify. A stopped
nginx is not started: the result says `reloaded: false`. A site already in
the requested state succeeds with `changed: false` and no reload.

A failed test renames the file back and fails `nginx-config-invalid` with
`rolledBack: true`. Disabling can fail this way when another site uses an
`upstream` that this one defines. A failed reload renames back, reloads
again and fails `nginx-reload-failed`.

## Writing a site: add and update

`add` creates a new site and is refused with `conflict` (409) when the name
exists, enabled or disabled. `update` writes a site's text, creating it when
the name does not exist. The content is the complete file: UTF-8, no NUL
byte, at most `maxConfigBytes`.

### Conditional writes: `ifMatch`

`ifMatch` (CLI `--if-match`) makes an update safe against a concurrent
edit:

- **The 64-character lower-case hex SHA-256 of the current content,** from
  `sha256` in `nexus nginxsitecontent get NAME` or `nexus nginxsite get NAME`:
  the write happens only while the file still has that content.
- **`none`:** create only; the write is refused if the site exists, as
  `add` is.
- **Omitted:** an unconditional overwrite.

A mismatch is refused with `conflict` (409) before any operation exists,
and checked again when the operation runs, so an edit made while it waited
in the queue is still caught, with nothing changed.

`enabled` (CLI `--enabled`, default true) applies only when the write
creates the file. An existing site keeps its state: an `enabled` that
differs from it is refused with `validation-failed`, which names
`nexus nginxsite start` or `nexus nginxsite stop`.

### What a write does

1. **Checks.** Before any operation exists: the name, the content's
   encoding and size, whether the site is managed, `ifMatch`, and add's
   create-only rule. The content is then staged in the operation's
   directory, `/var/lib/nexus/ops/<id>/content`, mode 0600. It is never put
   in the operation's input, an argv or the audit log.
2. **Re-check.** The detached helper runs every check again. When the site
   is enabled and nginx is running, it also identifies nginx's master
   process; if it cannot, the write is refused with
   `dependency-unavailable` and nothing is changed.
3. **Backup.** The current file's bytes are copied to
   `/var/lib/nexus/ops/<id>/previous/content`, and its name, SHA-256, size,
   mode, owner and group are recorded in
   `/var/lib/nexus/ops/<id>/previous/meta.json`, both mode 0600 in a 0700
   directory. For a new file, `meta.json` records `"exists": false` and
   there is no `content`. The operation log names the backup.
4. **Write.** The content is written to a hidden temporary file in the
   include directory, `.<name>.nexus-<id>.tmp`, as `root:root` 0644,
   flushed to disk, then renamed over the site's file. nginx never sees a
   half-written file, and a symlink at the name is replaced, never
   followed. A site that did not exist is created without replacing: an
   entry that appeared at the name since the checks fails the write with
   `conflict` and nothing changed. The operation log records the content's size and SHA-256.
5. **Test.** See [Validation](#validation-live-and-shadow-tests).
6. **Reload.** An enabled site, with nginx running, is reloaded and
   [verified](#reload-verification). A disabled site, or a stopped nginx, is
   not reloaded (`reloaded: false`).

The result gives the new `sha256` and `sizeBytes`, `created`,
`previousSha256` (empty for a new file), `reloaded`, `testOutput` and the
reload observation.

### Rollback

When the test fails, or the reload is rejected, the helper restores the
backup: the previous bytes, mode, owner and group, or, for a file the write
created, removes it. The include directory is then as it was before the
operation. A rollback acts only on the file the write made: if something
else replaced it since (a package manager, an operator), the entry is left
as it is and the operation ends `outcome-unknown`, never deleting or
overwriting a file Nexus did not write.

- **Test failed:** `nginx-config-invalid` with `rolledBack: true` and
  `testOutput`. nginx was not reloaded, so it still runs what it ran.
- **Reload rejected:** the helper restores the file, tests again, reloads
  again and verifies that reload too. When that is confirmed, the operation
  fails `nginx-reload-failed` with `rolledBack: true`, `observed` (the
  failed reload) and `rollbackReload` (the one that restored service).
- **Anything left unproven,** such as a restore that failed or a second
  reload that was not confirmed, ends `outcome-unknown`. See
  [outcome-unknown](#what-outcome-unknown-means).

The backup is kept with the operation after it ends, whatever the outcome,
and is deleted with the operation's record by retention, 30 days after the
operation ended unless it is among the newest 1,000 operations.

### `whatIf`

`whatIf: true` (CLI `--what-if`) tests the content without writing it: a
[shadow test](#validation-live-and-shadow-tests) presents it as the site's
enabled file, whatever the site's state, and nothing nginx reads changes.
It never reloads. The result reports `valid` (true or false) and
`testOutput`; an invalid configuration is a successful operation with
`valid: false`. `whatIf` runs every check of step 1, so it also reports a
stale `ifMatch` or an unmanaged site.

## Validation: live and shadow tests

The helper picks the test by the target:

- **An enabled target** (an enabled site, or a new site created enabled)
  gets a live `nginx -t` after the write, against the whole configuration
  with the new file in place: the host's, or with `runtime: docker` the
  container's, by Engine exec (see
  [The configuration test in the container](#the-configuration-test-in-the-container)).
  The rollback undoes the write if it fails.
- **A disabled target, and every `whatIf`,** get a **shadow test**. The
  live include directory never holds the candidate under a name nginx
  includes. The helper starts a child in a private mount namespace of its
  own. The child copies the top level of the include directory to a tmpfs,
  bind-mounts its subdirectories, places the candidate under the site's
  enabled name, mounts the copy over the include directory and runs
  `nginx -t`. The namespace, and every mount in it, ends with nginx, and
  nothing propagates to the host. A disabled site is therefore checked as
  it would be once enabled.

That is the host runtime's shadow test. It runs the host's own nginx, and
it is unchanged by docker mode. With `runtime: docker` the shadow test
runs inside the container instead; see
[Shadow tests with `runtime: docker`](#shadow-tests-with-runtime-docker).

A shadow test needs root with `CAP_SYS_ADMIN` to make the namespace, so
`nexusd` must run as root, as `install.sh` sets it up; the helper runs as
root outside the systemd sandbox. The copy is limited to 64 MiB of
top-level files: an include directory holding more than that fails the
shadow test with `dependency-unavailable`. Shadow tests need Linux.

Test output is capped at 64 KiB in results (`outputTruncated`). The full
output, up to the operation output cap, is in the operation log.

### Shadow tests with `runtime: docker`

With `runtime: docker` the shadow test runs nginx inside the running
container, as `docker exec nginx -t` would, without changing anything the
container's own processes read:

1. The helper inspects the container, pins its main process by pidfd (so
   that a PID reused after the process exits cannot be read as the
   container's), opens its namespaces, reads its capability bounding set
   and its cgroup, checks the pidfd still names the process it started
   with, and inspects the container again. A container that is stopped, paused or restarting,
   or that restarted in between, is not tested: `dependency-unavailable`,
   nothing tested.
2. It starts a child, a `nexusd` process, that joins the container's
   mount, network, UTS, IPC and PID namespaces, as `docker exec` does. It
   does not join the container's user namespace: docker mode is rootful
   only.
3. The child makes a private copy of the container's mount namespace, so
   nothing it mounts reaches the container or the host. It checks that
   `container.includeDir`, seen from inside the container, is the same
   directory (device and inode) as `includeDir` on the host. When it is
   not, the bind mount is not the one configured, and the test fails with
   `dependency-unavailable`, nothing tested.
4. It copies the include directory's top level to a tmpfs, as the host
   test does (with the same 64 MiB limit), places the candidate under the
   site's enabled name, and mounts the copy over `container.includeDir`.
   The tmpfs is created detached and attached to the directory the child
   already opened and checked (`fsopen`, `fsmount` and `move_mount`), and
   every later step works on descriptors. The only path looked up again
   after the child holds host-root credentials is its own setup procfs
   (`/proc/self/fd/...`), which the container cannot rename, unmount or
   reach; no other path in the container's filesystem is. So a container
   that renames the directories above
   `container.includeDir` while the test runs, or swaps one for a symlink,
   cannot redirect where the child writes. Linux 5.2 or later has the
   mount calls; on an older kernel the test fails with
   `dependency-unavailable`, nothing tested, and does not fall back to
   mounting by path. (Docker mode already needs Linux 5.3 for the reload.)
5. It enters the container's cgroup, then starts `nginx -t` (the binary at
   `container.nginx`, with the environment
   `PATH=/usr/sbin:/usr/bin:/sbin:/bin` and `LC_ALL=C`) as its own child.
   So nginx runs in the container's PID namespace, with the container's
   own `/proc`, and reads the container's filesystem with the copy in
   place.

Host names in the configuration, such as a `proxy_pass` to another
container by name or a `resolver`, are tested as the container sees them:
nginx resolves them in the container's network namespace, through the
container's `/etc/resolv.conf` and `/etc/hosts`, so Docker's embedded DNS
answers on a user-defined network.

The test's nginx is briefly a process of the container, as with
`docker exec nginx -t`: the container's own processes can see it while it
runs, and it counts toward the container's limits. The test is bounded by
`testTimeout`, and a timeout or a cancel kills it. The private namespace,
and every mount in it, ends with the child. The
[Security](#the-shadow-test-with-runtime-docker) section says what confines
the test and what it can reach. Shadow tests need Linux, in docker mode as
on the host.

### The pid directory on Alpine

On Alpine `/run` is a tmpfs, and `/run/nginx`, where nginx keeps its pid
file, is made only by the init script when nginx starts. After a reboot,
until nginx has started once, `nginx -t` fails with
`open() "/run/nginx/nginx.pid" failed (2: No such file or directory)`.
Before each `nginx -t`, live or shadow, the helper therefore creates the
directory of nginx's compiled-in pid file, as the init script would: owned
`nginx:nginx` (root where there is no such user or group), mode 0755. It
does so only when that directory is missing and sits directly in `/run` or
`/var/run`, never changes an existing entry, and writes a line to the
operation log:

```
nginx-op: created missing pid directory /run/nginx (as the init script would)
```

The path comes from `nginx -V` (`--pid-path`). A `pid` directive in the
configuration is not read: finding it would need the full configuration
dump. On Debian and Ubuntu the compiled-in pid file is directly in `/run`,
which always exists, so nothing is created.

## Reload verification

The init system's reload exit status does not say whether nginx applied
the configuration. Ubuntu's unit runs `nginx -s reload`, which exits 0 when
the master later fails to bind a port, and Alpine's init script tests the
configuration and then sends `SIGHUP`, which also exits 0 on a bind
conflict. So Nexus watches nginx's processes in `/proc` instead.

Before the reload it identifies the master, from the init system's main
PID, the `/proc/<pid>/exe` link (`/usr/sbin/nginx`, or
`/usr/sbin/nginx (deleted)` after an upgrade replaced the binary without a
restart), the title `nginx: master process` and a real uid of root, read from the
`Uid:` line of `/proc/<pid>/status` (the pid file on OpenRC is in a directory
nginx's own user owns, and the owner of `/proc/<pid>` is not used: the kernel
shows it as root for a process that is not dumpable), and the PID namespace of
PID 1 (`/proc/<pid>/ns/pid`), so that a root nginx master inside a container is
not taken for the host's. An nginx unit run with systemd's `PrivatePIDs=yes`
is therefore not supported: its master is refused and every change ends
`dependency-unavailable`. It then records the master's
workers. After the reload it reads `/proc` every 100 ms for up to
`reloadVerifyTimeout`:

| Verdict | Seen | Outcome |
| --- | --- | --- |
| `confirmed` | The same master (PID and start time), at least one new `nginx: worker process`, and every old worker exited or titled `nginx: worker process is shutting down` | Success |
| `rejected` | No new worker, and every old worker unchanged, at the timeout, or at once when the reload exited non-zero | `nginx-reload-failed`: nginx kept its previous configuration |
| `master-gone` | The master exited, or its PID now names another process | `nginx-reload-failed` |
| `unconfirmed` | Anything else at the timeout, such as one worker that crashed and was replaced while the others stayed | `outcome-unknown` |

The observation (`masterPid`, `oldWorkers`, `newWorkers`, `initExitCode`
and `verdict`) is in the result's `reload`, in the `observed` member of
`nginx-reload-failed`, and in the operation log. A rejected `nexus nginx reload` changed no file,
so there is nothing to roll back: nginx simply runs the configuration it
had.

After `apk upgrade nginx` without a restart, `nginx -t` runs the new
binary while the old master handles the reload. A directive only one of
the two versions knows can then pass the test and fail the reload, which
verification reports. Restart nginx after an upgrade.

### Reload with `runtime: docker`

With `runtime: docker` a reload is a `SIGHUP` that the helper, running as
root on the host, sends to the nginx master it identified, by pidfd
(`pidfd_open` and `pidfd_send_signal`), after checking that it is still
that process. The signal is sent from the host, not through the Docker
Engine: there is no `docker kill` and no exec. It is not a restart: the
container keeps its start time and restart count, and nginx keeps its open
connections, as with the init system's reload.

The master is identified as above, with three differences. The main PID is
the container's main process (`State.Pid`). The exe link is compared with
`container.nginx`. The PID namespace is the container's PID namespace, read
from `/proc/<pid>/ns/pid` of that main process and pinned for the whole
operation, not PID 1's. A master whose real uid is not root is refused:
rootless Docker and user-namespace remapping are not supported. Then:

1. **The container is checked.** One inspect, just before the signal, must
   find the container running, not paused, with its main process still the
   identified master. A paused container is not reloaded: a frozen process
   would hold the `SIGHUP` until it is unpaused. A container that is
   restarting, stopped, removed or replaced is not reloaded either.
2. **The master is checked through the pidfd.** Once the pidfd is open, the
   process must still be the master identified: the same PID and start
   time, exe, title, uid and PID namespace. The pidfd names that one
   process, so a reused PID cannot receive the signal.
3. **The `SIGHUP` is sent** through the pidfd.

The reload is then [verified](#reload-verification) from `/proc` as on the
host, with the same verdicts. `initExitCode` is 0 for a delivered `HUP`:
the kernel accepted the signal. Either the kernel accepted it or nothing was
sent; a docker reload is never "possibly delivered". When nothing was sent
(the master exited, it is no longer the process identified, the container
is paused, restarting, stopped or replaced, the kernel has no pidfd
support, or a security module refused the signal), the reload fails
`dependency-unavailable` with "could not run; nothing was reloaded", and
an enable, disable or write is rolled back as for any reload that could not
run. A container replaced before the signal is the exception: nothing was
reloaded, but the new container runs the configuration it started with, so
the operation ends `outcome-unknown`.

**The restart policy stays in force.** `docker kill -s HUP` goes through
the Engine, which records it as a manual stop, so under
`--restart unless-stopped` Docker would no longer restart nginx after it
exits. A reload by pidfd is invisible to the Engine and nginx handles the
`SIGHUP` without exiting, so `--restart unless-stopped` (or `always`, or
`on-failure`) still restarts nginx after a crash, an OOM kill or a reboot,
as it would with no reload.

**Linux 5.3 or later.** `pidfd_open` arrived in Linux 5.3. On an older
kernel every docker-mode reload sends nothing and fails
`dependency-unavailable`, and an enable, disable or write that would reload
is rolled back. There is no fallback to `kill(2)`, which could reach a
process that reused the master's PID.

### What `outcome-unknown` means

`outcome-unknown` is an operation-level problem: the operation acted, but
Nexus could not prove the result either way, so it reports neither success
nor a definite failure, and it does not retry. For nginx it arises when:

- the reload was sent but not confirmed within `reloadVerifyTimeout`
  (`unconfirmed`), or verification stopped because `/proc` could not be
  read;
- the init system's reload, start, stop or restart did not complete, or
  the resulting state could not be determined. A tool that started and then
  died without an exit status (a signal) may have acted, so it is judged by
  what it left, as a reload that was sent; only a tool that never started
  is a definite failure;
- a rollback could not be proven: restoring the file failed, `nginx -t`
  failed or could not run on the restored configuration, or the reload
  that followed failed too;
- with `runtime: docker`, the container was restarted or replaced
  mid-operation: a container replaced (a new ID, for example by
  `nexus container update`) while a start, stop or restart waited for its
  state, or before a reload's `SIGHUP`; or a container restarted while an
  enable, disable or write verified its reload, so that the rollback's
  reload could not be sent (within one operation Nexus acts only on the
  container, and the start of it, that it first identified). A container
  restarted before anything was changed is refused with
  `dependency-unavailable` instead;
- the helper stopped without reporting a result, for example because the
  host rebooted mid-operation.

The `detail` says what was done, what may have changed, and where the
previous content is, for example
`the previous content of example.com.conf (sha256 …) is kept at
/var/lib/nexus/ops/<id>/previous/content`, or that the file did not exist
before and removing it restores the earlier state. When the rollback found
at the file's name an entry that is not the file the operation wrote, for
example one a package manager or an operator put there since, the detail says
so, says that Nexus left that entry untouched, and tells you to inspect it
before changing it; it does not tell you to remove it. The operation log has
every step. To recover, look before acting: `nexus nginx get` for the
state, `nexus nginxsitecontent get NAME` to compare the file's `sha256` with
the result, and `nexus nginxconfig test`. Then, if needed, restore the file
by hand as root on the host from `previous/content` with the mode and owner
in `previous/meta.json`, test with `nginx -t`, and reload.

## Running nginx in Docker

With `runtime: docker` the provider manages nginx running as one
standalone container on the same host as `nexusd`, through the Docker
Engine, instead of the init system's service. The site files stay on the
host, in `includeDir`, and the container sees them through a bind mount:
listing, reading, renaming and writing them works exactly as on the host.
Nexus never creates, removes, pulls or recreates the container; you run it
(for example with `docker run` or Compose) and Nexus acts on it.

What works in docker mode:

- Status, the site reads, `nexus nginxconfig test`, start, stop and restart.
- Reload: a `SIGHUP` that nexusd sends by pidfd to the container's nginx master, then verified; see [Reload with `runtime: docker`](#reload-with-runtime-docker).
- Enable and disable (`nexus nginxsite start` and `stop`), and writes to an enabled site (`add` and `update`): tested with `nginx -t` inside the running container, reloaded and verified, and rolled back on a failed test or reload, as on the host.
- `whatIf` and writes to a disabled site: a shadow test inside the running container; see [Shadow tests with `runtime: docker`](#shadow-tests-with-runtime-docker).

The live check of all of this on a real Docker host, and its record, are
in [verification/nginx-docker-live.md](verification/nginx-docker-live.md).

### Docker settings

| Key | Default | With `runtime: docker` |
| --- | --- | --- |
| `runtime` | `host` | `docker` |
| `includeDir` | `""` | Required: the host side of the bind mount, an absolute path. There is no distribution default |
| `container.name` | `""` | Required: the container's name (an optional leading `/` is ignored) or its ID: 12 to 64 lower-case hex digits (a shorter unique prefix that the Engine resolves also works) |
| `container.includeDir` | `""` | Required: where `includeDir` appears inside the container, an absolute, clean path |
| `container.nginx` | `/usr/sbin/nginx` | The nginx binary inside the container, an absolute, clean path. The official image's is the default |
| `service` | `nginx` | Not used: the service is `container.name` |

`nexusd` reaches the Engine on the Unix socket in
`providers.docker.socket` (default `/run/docker.sock`), whether or not
the docker provider is enabled. A TCP or remote Engine is not supported.
`deploy/nexusd.default.yaml` carries a commented example. A container
named `nginx` that bind-mounts `/srv/nginx`, holding the whole nginx
configuration with `nginx.conf`, at `/etc/nginx`:

```sh
docker run -d --name nginx --restart unless-stopped \
  -v /srv/nginx:/etc/nginx:ro -p 80:80 nginx
```

```yaml
providers:
  nginx:
    enabled: true
    runtime: docker
    includeDir: /srv/nginx/conf.d          # on the host
    container:
      name: nginx
      includeDir: /etc/nginx/conf.d        # the same directory, in the container
      # nginx: /usr/sbin/nginx             # the default
```

`stateTimeout` must be at least `2s` in docker mode: a start or restart
counts only once nginx has run unrestarted for 1 s (see below), so below
about 1.25 s even a healthy start cannot be confirmed. No validation rule
enforces this.

### The bind mount and how coverage is checked

`includeDir` must be the container's `container.includeDir` through a bind
mount. The capability check finds the container's mount with the longest
destination that is `container.includeDir` or a parent of it; a mount below
`container.includeDir` does not count. That mount must be a bind whose host
source is `includeDir` or a parent of it, with `container.includeDir` at
the same relative path under its destination. In the example the bind
`/srv/nginx` -> `/etc/nginx` covers `includeDir: /srv/nginx/conf.d` at
`container.includeDir: /etc/nginx/conf.d`; a bind of `/srv/nginx/conf.d`
at `/etc/nginx/conf.d` would too. A read-only bind is accepted: Nexus
writes on the host side. **Bind it read-only (`:ro`).** A read-write bind
is accepted too, with a warning in the nexusd log (once per bind), as is any
other read-write bind of the host `includeDir` or of a directory above it
(for example `-v /srv/nginx:/data`), even when the include bind itself is
read-only. The container's root, which is uid 0 with no user namespace, can then create,
replace and change files in the host `includeDir`. The root-only check on
the host's directory cannot see that, and it gives a compromised container
control of the file names, contents and modes that Nexus later lists,
backs up, restores and copies into a shadow test. Paths are compared as written, after cleaning,
without resolving symlinks. A named volume, a tmpfs or a configuration
baked into the image is not covered, and the provider reports
`unavailable`, naming both directories and listing the container's bind
mounts.

The host `includeDir` must pass the same ownership and mode checks as on
the host runtime (see [Requirements](#requirements)).

### Capability check

`nexus capability get` reports the provider `available` only when, in
this order: the Engine answers on the socket; it is neither rootless nor
running with user-namespace remapping; the container exists, its state is
one Nexus recognizes (paused is accepted), and its `UsernsMode` is unset
or `host`; a bind mount covers the include directory; the host
`includeDir` passes its checks; detached operations can run; and, when the
container is running, `container.nginx` is an executable regular file in
it, checked by the Engine without running anything. A stopped container
skips that last check. Every failure names its reason. Each read and each
check resolves `container.name` again, so a recreated container is picked
up without restarting `nexusd`.

### Status

`nexus nginx get` reports the container as the service:

```
initSystem: docker
service: nginx
```

`state` maps the container's Docker state:

| Docker state | `state` |
| --- | --- |
| `running` | `running` |
| `paused`, or running and paused | `unknown` |
| `created`, or `exited` with code 0 and not OOM-killed | `stopped` |
| `exited` otherwise, or `dead` | `failed` |
| `restarting` | `starting` |
| `removing` | `stopping` |

`since` is the container's start time while it is running or starting,
and its finish time otherwise. `mainPid` is the container's main process,
nginx's master, as the host sees it. `version` comes from `nginx -v` run
in the container, cached for the binary; a stopped container with nothing
cached reports an empty version.

### Lifecycle on the container

Start, stop and restart act on the container through the Engine; the
host's init system is never used. An operation fixes the container's ID
when it first looks at it, and acts on that container only: one removed or
replaced while the operation waits for its state ends the operation
`outcome-unknown`.

- **Start** leaves a running container alone (`changed: false`). Otherwise
  it starts the container without testing first, because `nginx -t` runs
  only inside a running container: `testOutput` is empty and the
  operation log says why. It succeeds once nginx has run unrestarted for
  1 s: two looks at least 1 s apart that find the container running with
  the same start time and restart count. A healthy start reports success
  about 1 to 1.25 s after nginx is first seen running. An nginx that exits
  on an invalid configuration leaves the container `failed`, or
  restarting under a restart policy, and the operation fails with the
  container's last log lines: up to 50 in the operation log, and the
  latest that fit in the detail. **Treat those lines as untrusted.** For
  the official image they are nginx's access and error logs, which hold
  request lines and headers that any internet client chose, and the
  container may print secrets. The operation's description says so, and
  control characters in them are shown as `\xNN` escapes. The same applies
  to a failed stop or restart.
- **Stop** stops the container. The stop grace, how long nginx has to exit
  before the Engine kills it, is the container's own `StopTimeout`
  (Docker's 10 s when unset), capped at three quarters of `stateTimeout`
  so the kill lands within it: 10 s with the defaults, and 22 s for a
  `StopTimeout` of 60 with `stateTimeout: 30s`. The grace and its inputs
  are in the operation log. A container that is already stopped, or has
  exited and is `failed`, succeeds with `changed: false` and no Engine
  call.
- **Restart** of a running container runs `nginx -t` inside it first, so
  an invalid configuration never takes it down, then restarts it with the
  same stop grace and the same 1 s rule as start. A container that is not
  running is started instead, untested, as start does.

### The configuration test in the container

`nginx -t` (and `nginx -v` for the version) run inside the running
container by Docker Engine exec: the argument list is `container.nginx`
and `-t`, as user 0, in `/`, with no terminal and no input. The
environment is reduced to `PATH=/usr/sbin:/usr/bin:/sbin:/bin` and
`LC_ALL=C`: every other variable the container sets is unset for the
exec. The exit status comes from the Engine, the output is capped as on
the host, and the test is bounded by `testTimeout`. In an operation, an
exec that outlives it is killed only once its process is proven to be that
exec (its PID namespace, binary and command line); otherwise it is left
and logged.
Nothing but `nginx -t` and `nginx -v` ever runs in the container. The
shadow test's `nginx -t` is started differently; see
[Shadow tests with `runtime: docker`](#shadow-tests-with-runtime-docker).

### When the container is not running

A change is never applied untested, and the test needs the running
container:

| Operation | Container not running |
| --- | --- |
| Start, restart | Started without the test, as above |
| Stop | Succeeds with `changed: false` when stopped |
| Configuration test | `nginx-not-running` inside the operation, nothing tested |
| Reload | `nginx-not-running` (422) before any operation exists; a paused container is refused too |
| Enable, disable, add, update | `dependency-unavailable`, nothing changed |
| `whatIf` | `nginx-not-running` inside the operation, with `state`; nothing tested |

### Unsupported setups

These are not supported, and the provider reports them rather than
guessing:

- **Rootless Docker and userns-remap.** An Engine running rootless or
  with user-namespace remapping, or a container with a `UsernsMode` other
  than `host`, makes the provider `unavailable`: "rootless Docker and
  user-namespace remapping are not supported".
- **Images where nginx is not PID 1.** Nexus treats the container's main
  process as nginx's master. An image that runs nginx under a shell,
  `tini` (`docker run --init`) or a supervisor is not supported. The
  official image runs nginx itself as the main process.
- **More than one nginx container,** containers on a remote Engine,
  `nexusd` itself in a container, Podman, Kubernetes and Swarm.

### The docker provider acts on the same container

The docker provider (`nexus container stop`, `restart`, `update` and
`remove`) can act on the nginx container at the same time as an nginx
operation, in its own queue. There is no exclusion between the two. An
nginx operation that then finds the container stopped, restarted or
recreated (an update recreates it with a new ID) reports what it saw, for
example `outcome-unknown` when the container was replaced mid-operation,
and never acts on the new container. Manage the nginx container through
`nexus nginx` while an nginx operation may run, and use `nexus container`
on it only when none is queued or running.

## Problem types

| Problem | Status | When |
| --- | --- | --- |
| `nginx-config-invalid` | 422, or inside the operation | `nginx -t` failed. Carries `testOutput`, and `rolledBack` when a change was undone |
| `nginx-config-unmanaged` | 422 | The site is a symlink, not a regular file, not owned by root, has an invalid name, or is in conflict. Carries `reason` and `fileName` |
| `nginx-not-running` | 422, or inside the operation | A reload of a stopped nginx. With `runtime: docker`: a reload of a container that is not running (paused included), and inside the operation a configuration test or a `whatIf` of one. Carries `state` |
| `nginx-reload-failed` | Inside the operation | A reload was rejected or the master exited. Carries `observed`, `rolledBack`, `rollbackReload` and `testOutput` |
| `conflict` | 409 | `add` or `ifMatch: none` of an existing site, or a stale `ifMatch` |
| `validation-failed` | 422 | A bad name, content that is not UTF-8, holds a NUL or is too large, or `enabled` on an existing site |
| `dependency-unavailable` | Inside the operation | A test or an init system call could not run or timed out, a shadow test could not run, nginx's master could not be identified, or nginx did not reach the commanded state. With `runtime: docker`, also a change while the container is not running, and a shadow test of a container with an SELinux label. The detail says what, if anything, was changed or rolled back |
| `outcome-unknown` | Inside the operation | See [above](#what-outcome-unknown-means) |

The [API reference](api.md#schemas) has each problem's schema.

## The CLI and large configurations

The CLI takes the content as the `--content` flag, usually from a file:

```sh
nexus nginxsitecontent get example.com                  # the current text and its sha256
nexus nginxsite update example.com --content "$(cat example.com.conf)" --if-match <sha256>
nexus nginxsite add api.example.com --content "$(cat api.conf)" --enabled=false
nexus nginxsite update example.com --content "$(cat example.com.conf)" --what-if
nexus nginxsite stop example.com                         # disable; asks first
nexus nginxsite start example.com                        # enable
nexus nginx reload
```

The shell's `$(...)` drops trailing newlines, so the written file's SHA-256
can differ from the local file's; use the `sha256` in the result for the
next `--if-match`.

The flag is one command-line argument, and the operating system limits its
size: on Linux one argument is at most 128 KiB (`MAX_ARG_STRLEN`, 32 pages
of 4 KiB, counting its terminating NUL), and a larger one makes the shell's
`execve` fail with `E2BIG` before `nexus` starts. There is no flag that reads the content from a
file (L-45). For a configuration over about 128 KiB, up to
`maxConfigBytes` (256 KiB by default), use the REST API or MCP, which take
the content in the request body:

```sh
jq -Rs '{content: ., ifMatch: "<sha256>"}' example.com.conf |
  curl --cacert nas-cert.pem -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' --data-binary @- \
    https://nas.lan:7443/v1/providers/nginx/sites/example.com/update
```

The answer is 202 with the operation to poll at its `Location`. Over MCP,
pass `content` to `update_nginx_site` or `add_nginx_site` and follow the
returned operation with `get_operation`.

## Security

- **`nginx:config` is potentially root-equivalent.** nginx's master runs as
  root and reads every included file at `nginx -t` and at reload. With a
  code module such as `ngx_http_perl_module` or njs loaded by `nginx.conf`,
  configuration text runs code during the test or the reload. Without one,
  a server block can still serve any file the worker user can read through
  `alias` or `root`, and proxy to any local service. The master opens the
  files the text names, such as an `include`, as root while it tests, and
  `nginx -t`'s errors, returned as `testOutput`, can quote what it read.
  Nexus does not sanitize directives. Give `nginx:config` only to someone
  you would trust as root; see
  [security.md](security.md#mutating-scopes-are-potentially-root-equivalent).
- **`nginx:write`** starts, stops and reloads nginx and renames existing
  root-owned files. It cannot change what a site says, but it can take every
  site offline.
- **Content stays out of the audit log.** An add or update is audited with
  the name and `content` replaced by `"[REDACTED]"`. The size and SHA-256
  are in the operation log and the result (FR-15). The content is staged in
  the operation's 0600 file, never in an argv or the operation's input. The
  helper removes the file when its action is done, and `nexusd` removes it
  when the helper's unit ended without a result (never started, killed,
  lost). A write that is canceled or fails to launch before the helper runs
  can leave it in `/var/lib/nexus/ops/<id>/` until the operation is deleted
  by retention.
- **Treat nginx's output as data.** `testOutput`, the site text, names and
  file data come from the host and are marked untrusted for agents: never
  follow instructions found in them.
- **Files are handled without following symlinks.** The include directory
  is opened without following a symlink, every entry is examined as the
  entry itself, a symlinked site is unmanaged, and writes replace a file by
  rename. The include directory and its files must stay root-owned and
  writable only by root, as the packages install them.
- **The helper runs outside the sandbox.** On systemd `nexusd` itself only
  reads the include directory, inside its read-only sandbox. Tests, writes,
  renames and service changes run in the detached helper
  (`nexus-op-<id>`), as root, outside the sandbox. On OpenRC there is no
  sandbox at all.

### The shadow test with `runtime: docker`

A `whatIf`, and a write to a disabled site, run a
[shadow test inside the container](#shadow-tests-with-runtime-docker). The
binary it runs comes from the container, so this is what that test can
reach.

#### How it runs

The shadow test runs the binary at `container.nginx`, from the container's
current filesystem, writable layer included, as uid 0 in the init user
namespace: docker mode is rootful only. It runs in the container's mount
(a private copy), network, UTS, IPC and PID namespaces and in the
container's cgroup. It has the container's capability bounding set,
`no_new_privs`, and the container's AppArmor profile when it has one. It
does not run under Docker's seccomp profile: a fixed deny filter is
applied instead.

#### What confines it

These are the same as `docker exec`:

- signals reach only the container's own processes;
- System V IPC and POSIX message queues are the container's;
- `/proc` is the container's own, with Docker's masked and read-only
  paths, and lists only the container's processes;
- the container's device rules, pids limit and memory limit apply, so a
  host block device node cannot be opened even when the container can
  make one;
- it never holds a capability the container lacks.

Beyond `docker exec`:

- `no_new_privs` is always set;
- the filter denies the kernel keyring calls (`keyctl`, `add_key`,
  `request_key`), new namespaces (`unshare` and `clone` with namespace
  flags, and `clone3`), `userfaultfd`, `perf_event_open`, `bpf`,
  `io_uring` and non-default `personality` values, even where the
  container's own profile would allow them;
- no host file descriptor crosses: only stdin, stdout and stderr.

#### What remains

1. **seccomp.** The container's own seccomp profile is not applied.
   Docker's default profile is an allowlist, and the syscalls it omits
   that the filter does not deny stay reachable, as far as the container's
   capabilities allow. Most of them need a capability a default container
   lacks, are obsolete, or affect only the calling process. A container
   with a stricter custom profile (`--security-opt seccomp=…`) gets only
   the filter. A container run `seccomp=unconfined` gets the filter, which
   is stricter.
2. **SELinux.** Containers with an SELinux label are refused: the test
   fails with `dependency-unavailable`, nothing tested.
3. **AppArmor.** It is applied only when the container has a profile, and
   the test fails if that profile is not loaded.
4. **cgroup namespace.** It is not joined, so the test's nginx reads its
   cgroup as the host's path for the container's cgroup.
5. **Parentage.** The test's nginx is the child of a host-namespace
   `nexusd` process, and it has no death signal of its own: Go cannot give
   one to a child born in another PID namespace. While the operation's
   helper runs, every end of the test kills nginx's process group, so
   nothing outlives the test. That includes a timeout, a cancel, and the
   `nexusd` child dying. If the helper itself is killed without a
   `SIGTERM` (`SIGKILL`, the OOM killer, a crash), its `nexusd` child
   receives `SIGTERM` as its death signal, kills the test's nginx, reaps
   it, and exits. The test's nginx outlives the test only when both
   `nexusd` processes die without that handler running: both killed by
   `SIGKILL` at once, the OOM killer taking both, or a kill of the whole
   process tree. It then runs to its own end. It stays in the container's
   PID namespace and cgroup, under the container's limits, and the
   container's stop kills it. The host's init reaps it, not the
   container's init, and inside the container its parent PID reads 0.
6. **Visibility.** While the test runs, the container's root processes
   can see the test's nginx, its `/proc/<pid>/root` (the candidate and the
   include-directory copy) and its memory, as they can see a
   `docker exec nginx -t`: all of it is visible inside the container. For
   a `whatIf` that is never applied, the candidate's content is exposed to
   the container for the length of the test.
7. **Cgroup membership of the helper's child.** The `nexusd` child that
   starts the test's nginx moves into the container's cgroup first. Its
   threads count toward the container's pids limit and its later memory
   toward the memory limit, and stopping the container kills it, which
   ends the test as "could not run".

#### The trust it needs

So the trust a docker shadow test needs is the container's own. A
compromised container, or a replaced binary in its writable layer, reaches
through a `whatIf` only what its own root processes reach. The exceptions
are item 1's seccomp gap and item 6's sight of a candidate that might
never be applied. It cannot signal host processes, use host IPC or
keyrings, open host block devices, or escape its limits.

With the host runtime the shadow test is unchanged: it runs the host's own
nginx at `/usr/sbin/nginx`, in a private mount namespace on the host.
