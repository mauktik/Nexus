# nginx in Docker on a real host: the live gate (NFR-5)

Work item 6.2 of nginx-docker-runtime. This page has the procedure, the
script that runs it (`test/live/nginx-docker-check.sh`), the rule for when
the page may say `passed`, and the slots that a real run fills.

**Status: `pending-live-gate`**

No real-host run has been recorded yet. Until the scrubbed transcript of a
real run is committed with this page filled, running nginx in Docker is an
**owed live gate**, recorded in the pull request and in project memory. A
green T0 or T1 run (the unit tests, and `TestNginxDocker*` in the harnesses'
nested Engine) does not close it, and dry-run output is never committed as
evidence.

- [What the check proves](#what-the-check-proves)
- [Before you start](#before-you-start)
- [What it touches](#what-it-touches)
- [Procedure](#procedure)
- [An interrupted run](#an-interrupted-run)
- [How the readbacks are done](#how-the-readbacks-are-done)
- [Run identity](#run-identity)
- [Transcript](#transcript)
- [Known before the run](#known-before-the-run)

## What the check proves

The T1 suite ran the provider against the official image in each harness's
nested Docker Engine. This check runs the release tarball's `nexusd`, with
`providers.nginx.runtime: docker`, on a real rootful Docker host, against
the official `nginx` image running standalone as the container `nginx`,
with its configuration bind-mounted from the host and restart policy `no`.
It drives the real `nexus` CLI and reads every result back without Nexus,
over SSH. It records six items, the six of NFR-5:

1. the capability check reports nginx available, with the bind mount
   covering the include directory, on an Engine that is neither rootless
   nor remapped;
2. start, stop and restart, each read back with `docker inspect` (only with
   `--with-lifecycle`);
3. a reload, confirmed, with the master and the workers read from the
   host's `/proc`, no Engine `kill` event in `docker events` and an
   unchanged `.State.Pid` and `StartedAt`: the `SIGHUP` went by pidfd, not
   through the Engine (D-15). With restart policy `no`, an Engine `kill -s
   HUP` leaves `RestartCount`, `Pid` and `StartedAt` as they were, so only
   the events window tells the two apart; the script reads it to the end of
   the second after the check, since `date +%s` truncates;
4. an invalid write to an enabled site, rolled back to the same SHA-256,
   with nginx still serving;
5. `whatIf`, valid and invalid, leaving no trace in the container's mounts
   or under the bind mount's host directory;
6. writes to a disabled site, shadow-tested.

The run counts only for the binary it exercised. Step 0 reads the run's
identity before anything changes, and the last steps tie it to the pull
request's head: the binary that ran is the release's, and the release's
commit is the code the pull request merges.

## Before you start

On the Docker host (`example.com` below):

- A rootful Docker Engine: neither rootless nor with `userns-remap`. Linux
  5.3 or later (A-31): a docker-mode reload sends its `SIGHUP` by pidfd, so
  on an older kernel the script stops before item 3 and the page cannot
  pass.
- The official image, run standalone as the container `nginx`, restart
  policy `no`, with the whole nginx configuration bind-mounted from
  `/srv/nginx`. A copy of the image's own configuration is enough; its
  `nginx.conf` includes `conf.d/*.conf` inside `http`:

  ```
  mkdir -p /srv/nginx
  docker run --rm nginx:1.30.8 tar -C /etc/nginx -c . | tar -C /srv/nginx -x
  chown -R root:root /srv/nginx
  docker run -d --name nginx --restart no -v /srv/nginx:/etc/nginx:ro nginx:1.30.8
  ```

  The image must have a `RepoDigests` entry (pulled, not built locally):
  step 0 records it, and the `passed` rule wants `nginx@sha256:<64 hex>`.
  The image's `curl` reads the test site back from inside the container.
- `nexusd` from the release tarball of the pull request's head, installed
  with its `install.sh` ([install.md](../install.md)) after the tarball's
  signature and sum verified. Take the sum of its `nexusd` binary, from the
  release's published sums or with `sha256sum` of the extracted binary:
  that is `--release-sha256`. The release tag must name the pull request's
  head commit (tag the head, then `make release VERSION=<tag>`), because
  `nexusd` embeds only its version.
- The nginx provider in docker mode, and the nexusd provider enabled, in
  `/etc/nexus/nexusd.yaml`, then a restart of `nexusd`. Step 0 reads the
  version with `nexus nexusd get`, which needs both that provider and the
  `nexusd:read` scope:

  ```yaml
  providers:
    nexusd:
      enabled: true
    nginx:
      enabled: true
      runtime: docker
      includeDir: /srv/nginx/conf.d
      container:
        name: nginx
        includeDir: /etc/nginx/conf.d
  ```

- A token with the nginx scopes and `nexusd:read` (for step 0's `nexus
  nexusd get`), created on the host:

  ```
  nexusd token create --name nginx-docker-check --scope nginx:read --scope nginx:write --scope nginx:config --scope nexusd:read --expires 1d
  ```

  Pass it in `NEXUS_TOKEN`. As in `nginx-check.sh`, the script runs itself
  again once with `NEXUS_TOKEN` removed from its environment and the token
  on file descriptor 3, so no process it starts has the token in its
  environment; the token reaches only `nexus host add --token-stdin` and
  the transcript check, on standard input. `token-env` and `token-absent`
  check this. Revoke the token afterwards: `nexusd token revoke
  nginx-docker-check`.

On the machine you run the script from: a checkout of this repository with
the release tags fetched (`git fetch --tags`; step 0 runs `git rev-parse
<version>^{commit}` there), the `nexus` CLI of the same release, SSH to the
host as root (or a user with `sudo` that needs no password), and `gh` for
the last steps. Set `NEXUS_URL` to `nexusd`'s address as this machine
reaches it; the certificate is pinned to `nexusd tls fingerprint`, read on
the host over the same SSH connection.

## What it touches

Without `--yes` the script changes nothing. It reads the run identity and
the facts (the provider, the container's mounts, a spare port inside the
container), prints the plan, and exits 0.

| What | When | Undone by |
| --- | --- | --- |
| One disposable site, `nexus-check-<8 hex>.conf` in the include directory, listening only on `127.0.0.1:<port>` inside the container, `server_name nexus-check-<8 hex>.invalid`. The port is checked first: nothing in the container listens on it (`docker exec nginx cat /proc/net/tcp /proc/net/tcp6`) and no file under the bind mount's host directory names it in a `listen` directive | Items 2 to 6 | Removed with `rm` as root on the host (the provider cannot delete), then `nginx -t` and `nginx -s reload` inside the container |
| Reloads of nginx, by `nexusd` (a `SIGHUP` by pidfd to the container's master) | The site's add, items 3 and 6's disable, and one `nginx -s reload` in the cleanup | Not undone: a reload keeps the master and replaces the workers gracefully |
| `/var/lib/nexus-nginx-docker-check/` (0700) on the host: the run's state and the snapshot of the bind mount's host directory | The whole run | Removed |
| `nexus nginx stop`, `start` and `restart` | **Only with `--with-lifecycle`** (item 2). Every site the container serves is offline for a few seconds | The container is left running; the cleanup starts it whenever the run stopped it |

It never edits `nginx.conf` or any other site, and never stops, starts or
restarts the container without `--with-lifecycle`. It records type, mode,
owner, size, mtime and SHA-256 of every other file under the bind mount's
host directory before the first change, and fails `untouched` if anything
differs after the site is gone. The `whatIf` names, `nexus-check-<8 hex>-w`,
never become files. The operations stay in `nexusd`'s operation history and
audit log, under the token's name.

## Procedure

From the checkout, with the `nexus` CLI of the release on the `PATH`:

0. **Step 0, the run identity (TC-L0).** Every run, plan-only included,
   reads the [Run identity](#run-identity) first: the version from
   `nexus nexusd get`, the commit from `git rev-parse <version>^{commit}`
   here, `sha256sum /proc/<nexusd pid>/exe` on the host (the binary that
   runs), `uname -r`, `docker version -f '{{.Server.Version}}'`, and the
   `RepoDigests` entry of the container's image. With `--yes` the run stops
   before item 1, with nothing changed, when any of these fails, when the
   running binary's sum is not `--release-sha256`, or when the version is
   not exactly a release tag (`v<major>.<minor>.<patch>`, with an optional
   `-rc<n>`; a `git describe` form such as `v0.1.0-rc5-3-g1a2b3c4`, a
   `-dirty` or a `dev` build names no single commit). On a kernel below 5.3
   `--with-lifecycle` is refused at this step, with nothing changed; without
   it the run stops before item 3, after item 1.

1. Read the plan. This changes nothing:

   ```
   NEXUS_TOKEN=<token> NEXUS_URL=https://example.com:7443 \
     sh test/live/nginx-docker-check.sh --ssh root@example.com \
     --release-sha256 <hex> --transcript "${TMPDIR:-/tmp}/nexus-live/nginx-docker-0-plan.txt"
   ```

   Check the run identity, the bind mount it found and the chosen port. The
   raw transcript names the real host, so it is written outside the
   checkout by default (`${TMPDIR:-/tmp}/nexus-live/`, created `0700`; the
   script refuses an existing one that is a symlink, that another user owns
   or that the group or others can write, and appends through one open
   descriptor), and the script
   refuses a `--transcript` inside a git work tree unless git ignores that
   name. Never `git add` it before it is scrubbed (step 5).

2. The check, in a maintenance window, with the lifecycle steps. **Every
   site the container serves is offline from the stop until the start, a
   few seconds:**

   ```
   NEXUS_TOKEN=<token> NEXUS_URL=https://example.com:7443 \
     sh test/live/nginx-docker-check.sh --ssh root@example.com \
     --release-sha256 <hex> --yes --with-lifecycle \
     --transcript "${TMPDIR:-/tmp}/nexus-live/nginx-docker-1-check.txt"
   ```

   Without `--with-lifecycle` item 2 does not run, its slots stay blank and
   the exit status is 3: such a run cannot pass the page. The run ends with
   its own cleanup (the site removed, `cleanup-removed` listing nothing
   named `nexus-check-*` in the include directory) and then prints this
   page's "Run identity" and "Transcript" sections, filled. The script
   writes each verdict: `pass` only when the observed readback equals the
   expected text, `fail` otherwise. Never edit a verdict by hand.

3. Revoke the token.

4. **TC-L7, binding the run to the pull request.** Record `PR head` from
   `gh pr view <n> --json headRefOid`. It must equal `nexusd commit`. If the
   pull request gained a commit after the run, the run is void: repeat it on
   the new head's release build.

5. Scrub the transcript (no host name, address, path or name of the real
   environment; placeholders only, as in this page), copy it to
   `docs/verification/nginx-docker-live/transcript.txt`, and paste the
   script's two sections into this page. Commit the transcript and this
   page as the only change on top of the pull request's head.

6. Run `git diff --name-only <PR head> HEAD` on the branch. It must list
   only files under `docs/verification/nginx-docker-*`, so no code changed
   between the binary that ran and the code the pull request merges. Paste
   its output into the pull request.

7. Set the status to `passed` only when the rule below holds, and run
   `go test ./test/buildsys/ -run TestNginxDockerLiveDoc`, which checks it.

**The `passed` rule (TC-102).** The status may be `passed` only when every
slot on this page is filled (none of the blanks below remains), all six
verdicts are exactly `pass`, `nexusd commit` and `PR head` are both 40
lowercase hex digits and equal, `installed binary sha256` and `release
binary sha256` are both 64 lowercase hex digits and equal, `nexusd version`
is exactly a release tag, `kernel` is 5.3 or later, `image digest` is
`nginx@sha256:<64 hex>`, and, where `git` and the tag are available,
`git rev-parse <nexusd version>^{commit}` equals `nexusd commit`.

**Exit status:** 0 every item passed; 1 an item or a check failed; 2
refused (a precondition failed, or step 0 stopped the run); 3 nothing
failed but an item did not run. Each `RESULT <id>: <status> - <detail>`
line is one check, and the summary at the end lists them all.

## An interrupted run

Press Ctrl-C **once**. The EXIT trap then ignores further interrupts and:

1. removes the disposable site's files, before any call to `nexus`;
2. waits for the nginx operation the run submitted, and any other nginx
   operation still queued or running, to end (a queued one it submitted is
   canceled), each `nexus` call bounded to 20 s; if it waited, it removes
   the site again, since a rollback after the first removal could have put
   a file back;
3. starts the container if the run stopped or restarted it and it is not
   running, and reports loudly if that fails; otherwise, if the site was
   ever enabled, runs `nginx -t` and `nginx -s reload` inside the
   container. That reload is nginx's own signal to its master, not the
   Engine's kill, so it leaves the restart policy in force (A-56). If
   `nginx -t` fails, it reloads nothing and reports loudly;
4. lists the include directory: any `nexus-check-*` entry left fails
   `cleanup-removed`, and the state is kept;
5. compares the snapshot, writes the page's sections with whatever items
   ran (the others stay blank), prints the summary, and removes its state:
   the files it wrote there (`state`, `state.new`, `snap.before`,
   `snap.after`), by name, and then the directory if that left it empty.

If even that is cut short (a `kill -9`, the SSH link lost), the state stays
in `/var/lib/nexus-nginx-docker-check` on the host, a new run refuses to
start, and this undoes it:

```
NEXUS_TOKEN=<token> NEXUS_URL=https://example.com:7443 \
  sh test/live/nginx-docker-check.sh --ssh root@example.com --yes --cleanup \
  --transcript "${TMPDIR:-/tmp}/nexus-live/nginx-docker-cleanup.txt"
```

`--cleanup` refuses a state directory that holds anything but those four
files, or none of them (for example when `NGINX_DOCKER_CHECK_STATE` names
another program's directory): it deletes nothing there. Without the state
file, `--cleanup` asks the provider for the include directory and removes
every `nexus-check-<8 hex>` entry it finds there.

## How the readbacks are done

Every readback is outside Nexus, on the host, over SSH:

- **The run identity:** as in step 0 above. The `nexusd` process is the one
  `pidof nexusd` finds, narrowed to the `serve` process when there are
  several.
- **The container:** `docker inspect -f '{{.State.Status}} {{.State.Pid}}
  {{.State.StartedAt}} {{.RestartCount}}' nginx`, the mounts as `Type Source
  Destination` lines (the covering bind is the one with the longest source
  that is the include directory or a parent of it), `docker info -f '{{json
  .SecurityOptions}}'`, and the restart policy and AppArmor profile, which
  item 1 logs.
- **The master and the workers:** `.State.Pid` is the master. From the
  host's `/proc`: `readlink /proc/<pid>/exe` (A-7, ASM-3),
  `readlink /proc/<pid>/ns/pid` against `/proc/1/ns/pid`, its command line,
  and its children titled exactly `nginx: worker process`. A reload is
  applied when no old worker is still an active worker and there is a new
  one.
- **No Engine kill:** the host's clock is read before the reload (`t0`) and
  after the readbacks (`t1`), and `docker events --since <t0> --until <t1>
  --filter container=nginx --filter event=kill` must print nothing.
- **Files:** `ls -ln` and `sha256sum` of `<site>.conf` and
  `<site>.conf.disabled` on the host. The sums are compared with the
  SHA-256 of the text the script sent, computed on the machine running it.
- **Serving:** `docker exec nginx curl -sS -m 5 http://127.0.0.1:<port>/`
  (BusyBox `wget` when the image has no curl), which answers
  `nexus-check <8 hex> M<n>` for the live text `M<n>`.
- **No trace:** `docker exec nginx cat /proc/1/mountinfo` (its SHA-256) and,
  for every entry under the bind mount's host directory, type, mode, owner,
  size, mtime and SHA-256, before and after.

The observed value of each item is built from these readbacks: each part
is the expected phrase when its readback matched, and otherwise names what
was read. The raw values are in the transcript above the item's `RESULT`
line.

## Run identity

Filled by step 0, except `PR head`, which the last steps fill. A blank slot
is six underscores.

- nexusd version: ______
- nexusd commit: ______
- PR head: ______
- installed binary sha256: ______
- release binary sha256: ______
- kernel: ______
- Engine version: ______
- image digest: ______

## Transcript

The scrubbed transcript: `nginx-docker-live/transcript.txt` (committed with
the filled page). Each item's expected text is the script's own, and the
script writes the observed value and the verdict.

### NFR-5 item 1

- expected: capability nginx enabled, initSystem docker; a bind mount covers includeDir; SecurityOptions without name=rootless or name=userns
- observed: ______
- verdict: ______

### NFR-5 item 2

- expected: stop: docker exited, Pid 0, Nexus stopped; start: docker running, Pid = Nexus mainPid, curl M1; restart: docker running, new Pid and StartedAt, Pid = Nexus mainPid, curl M1
- observed: ______
- verdict: ______

### NFR-5 item 3

- expected: verdict confirmed; masterPid = .State.Pid; workers replaced; .State.Pid, StartedAt and RestartCount unchanged; no kill event; curl M2; exe /usr/sbin/nginx; cmdline nginx: master process; pid namespace differs from the host init
- observed: ______
- verdict: ______

### NFR-5 item 4

- expected: Failed nginx-config-invalid; sha256sum = the pre-write sha256; curl M2; workers unchanged
- observed: ______
- verdict: ______

### NFR-5 item 5

- expected: valid whatIf: Succeeded, valid true; invalid whatIf: Succeeded, valid false; mountinfo unchanged; listing and sha256 under the bind directory unchanged
- observed: ______
- verdict: ______

### NFR-5 item 6

- expected: disable Succeeded; valid write Succeeded, sha256sum = sha256 of the sent text, not reloaded; invalid write Failed nginx-config-invalid, sha256sum unchanged; mountinfo unchanged
- observed: ______
- verdict: ______

## Known before the run

What the real run confirms or refutes, and what it cannot:

- **A-3.** In the official image the error log is a link to `/dev/stderr`,
  which resolves only inside the container's PID namespace, so the shadow
  test's `nginx -t` must be forked into it. WI 1.4's spike and the harness
  runs confirmed it; item 5's valid `whatIf` (`valid true`) confirms it on
  the real host's kernel and image.
- **A-7 and ASM-3.** The host's `readlink /proc/<pid>/exe` of the
  container's master reads the in-container path `/usr/sbin/nginx`, which
  the reload's identity check compares with `container.nginx`. Item 3
  records it. Any other value reopens WI 4.1.
- **ASM-1.** The container's main process is nginx's master: item 3 reads
  its command line (`nginx: master process ...`) and the provider's
  `masterPid` equals `.State.Pid`. `nexusd` runs as root on the same host
  as the Engine.
- **A-31.** The kernel is 5.3 or later, recorded as `kernel`.
- **D-13's residuals (A-42),** accepted by the user and documented in
  [nginx.md](../nginx.md#what-remains): the container's seccomp profile is
  not applied to the shadow test, only Nexus's own filter; SELinux-labelled
  containers are refused; AppArmor applies only when the container has a
  profile; the cgroup namespace is not joined; the shadow nginx can outlive
  the test only when both `nexusd` processes die together; the container's
  root processes can see the shadow nginx while it runs; and the `nexusd`
  child counts toward the container's limits. The live run does not change
  any of these.
- **AppArmor on the target (A-46, A-55).** Item 1 logs the container's
  `AppArmorProfile`. When it is a profile (such as `docker-default`), item 5
  exercises the shadow test's move into that profile, and item 3 shows that
  the profile lets the host's pidfd `SIGHUP` through. When it is empty or
  `unconfined`, A-46 is not exercised by this run and stays owed. The
  container's AppArmor profile, from item 1: ______
- **The restart policy.** The run uses restart policy `no`. That a pidfd
  reload leaves `unless-stopped` in force (A-56) is shown by the T1 case
  `TestNginxDockerRestartPolicyAfterReload` (TC-141), with `docker kill -s
  HUP` as its negative control, not by this run.
