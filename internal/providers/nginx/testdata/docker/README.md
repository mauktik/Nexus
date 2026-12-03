# Docker Engine fixtures (nginx-docker-runtime WI 2.1)

Answers of a real Docker Engine to the requests the docker runtime makes,
captured once with `curl --unix-socket /run/docker.sock` and scrubbed to
placeholders. `fakeengine_test.go`'s fake Engine is pinned to them by
`engine_fidelity_test.go` (TC-20, TC-22, TC-E1); `TestDockerFixtureProvenanceAndScrub`
(TC-21) checks this table against the directory and scans every fixture.
The `spike/` directory is WI 1.4's, with its own README.

## The capture

- **Engine:** Docker Engine 29.2.1, API 1.53, rootful, on an Ubuntu 24.04.4
  LTS aarch64 Linux VM (kernel 6.8.0-100-generic, cgroup v2, AppArmor on):
  the WI 1.4 spike's Engine. Every request went to `/v1.53/...` on the
  Engine's own socket, from inside the VM.
- **Image:** the official `nginx:1.30.8`,
  `nginx@sha256:755983e0e0e568e4c86297cc91485d7a6f9fb73e42d8a19cdba3eac9e8b8cfc9`.
- **Container:** a disposable one made only for the capture, named
  `nginx`, bind-mounting `/srv/nginx` (a copy of the image's `/etc/nginx`)
  on `/etc/nginx`, started with no `-e`, `--env-file`, `--label` or
  `--hostname` flag: `docker create --name nginx -v /srv/nginx:/etc/nginx
  nginx:1.30.8`, then `docker start`, `docker pause`, `docker unpause`,
  `docker stop` as each row says. "Invalid" means `INVALID;` written to
  `/srv/nginx/conf.d/x.conf`. It was removed after the capture.
- **Date:** 2026-12-01 for every captured row.

`C` below is `curl -sS --unix-socket /run/docker.sock`, and `$U` is
`http://example.com/v1.53` (the Engine ignores the host part). Exec rows
send `{"User":"0","WorkingDir":"/","AttachStdin":false,"AttachStdout":true,"AttachStderr":true,"Tty":false,"Env":E,"Cmd":X}`
with `E` = `["PATH=/usr/sbin:/usr/bin:/sbin:/bin","LC_ALL=C","HOSTNAME","TERM","NGINX_VERSION","NJS_VERSION","NJS_RELEASE","ACME_VERSION","PKG_RELEASE","DYNPKG_RELEASE"]`
(`execEnv` of the captured `Config.Env`, A-8), then start it with
`{"Detach":false,"Tty":false}` and inspect it.

## The scrub (CON-1)

- Dropped from every inspect: `NetworkSettings`, `GraphDriver`, `LogPath`,
  `ResolvConfPath`, `HostsPath`, `HostnamePath`, `Config.Labels` (the
  image's `maintainer` label holds an email address), `HostConfig.LogConfig`,
  and three fields the code does not read: `ImageManifestDescriptor` (registry
  URLs), `HostConfig.MaskedPaths` and `HostConfig.ReadonlyPaths`.
- Replaced: every container ID by the placeholder
  `0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef`,
  `Config.Hostname` by its first 12 hex digits, and every exec ID by
  `fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210`.
- Kept: `Created`, the `State` times and PIDs (capture-time values in the
  VM), the image digest.
- Status-only answers (`.txt`) keep the status line and the
  `Api-Version`, `Content-Type`, `Connection`, `Upgrade` and
  `X-Docker-Container-Path-Stat` headers. The stat headers' `mtime` was
  rewritten from the VM's local offset to UTC, the same instant.
- `info-rootful.json` keeps only `ServerVersion` and `SecurityOptions`.
- `exec-*.json` hold the exec's create request and answer, the start
  answer's `Content-Type` and its stdcopy frames decoded as
  `{stream, text}`, and the inspect answer. `logs-emerg.bin` is the raw
  multiplexed body.
- `inspect-crashloop.jsonl` keeps, per poll, `t_ms` (the poll's send time
  after the first `StartedAt`), `Id`, `Name`, `RestartCount`, `State` and
  `HostConfig.RestartPolicy`.

## Rows

| File | Engine | Image digest | Command | Date | HTTP status | Synthetic |
|---|---|---|---|---|---|---|
| `inspect-created.json` | 29.2.1 | sha256:755983e0e0e5 | created, never started; `C $U/containers/nginx/json` | 2026-12-01 | 200 | no |
| `inspect-running.json` | 29.2.1 | sha256:755983e0e0e5 | after `docker start nginx`; `C $U/containers/nginx/json` | 2026-12-01 | 200 | no |
| `inspect-paused.json` | 29.2.1 | sha256:755983e0e0e5 | after `docker pause nginx`; `C $U/containers/nginx/json` | 2026-12-01 | 200 | no |
| `inspect-exited-0.json` | 29.2.1 | sha256:755983e0e0e5 | after `docker stop nginx`; `C $U/containers/nginx/json` | 2026-12-01 | 200 | no |
| `inspect-exited-1.json` | 29.2.1 | sha256:755983e0e0e5 | invalid, then `docker start nginx` (nginx exits 1); `C $U/containers/nginx/json` | 2026-12-01 | 200 | no |
| `inspect-running-stoptimeout.json` | 29.2.1 | sha256:755983e0e0e5 | re-created: `docker run -d --name nginx --stop-timeout 60 -v /srv/nginx:/etc/nginx nginx:1.30.8`; `C $U/containers/nginx/json` | 2026-12-01 | 200 | no |
| `inspect-404.json` | 29.2.1 | sha256:755983e0e0e5 | `C $U/containers/nope/json` | 2026-12-01 | 404 | no |
| `kill-409-stopped.json` | 29.2.1 | sha256:755983e0e0e5 | exited; `C -X POST "$U/containers/nginx/kill?signal=HUP"` | 2026-12-01 | 409 | no |
| `kill-paused.txt` | 29.2.1 | sha256:755983e0e0e5 | paused; `C -X POST "$U/containers/nginx/kill?signal=HUP"` (the Engine signals the frozen task) | 2026-12-01 | 204 | no |
| `exec-409-stopped.json` | 29.2.1 | sha256:755983e0e0e5 | exited; `C -X POST -d <exec of /usr/sbin/nginx -t> $U/containers/nginx/exec` | 2026-12-01 | 409 | no |
| `exec-409-paused.json` | 29.2.1 | sha256:755983e0e0e5 | paused; `C -X POST -d <exec of /usr/sbin/nginx -t> $U/containers/nginx/exec` | 2026-12-01 | 409 | no |
| `stop-304.txt` | 29.2.1 | sha256:755983e0e0e5 | exited; `C -X POST $U/containers/nginx/stop` | 2026-12-01 | 304 | no |
| `start-304.txt` | 29.2.1 | sha256:755983e0e0e5 | running; `C -X POST $U/containers/nginx/start` | 2026-12-01 | 304 | no |
| `start-dead.json` | moby docker-v29.2.1 source | none | no capture: a stock Engine cannot make a container `dead` on demand. Derived from moby `daemon/start.go` `validateState`, `errdefs.Conflict("container is marked for removal and cannot be started")`, which the API answers with 409 (A-38) | 2026-12-01 | 409 | yes: no capture, source moby daemon/start.go validateState |
| `exec-t-valid.json` | 29.2.1 | sha256:755983e0e0e5 | running; exec `X=["/usr/sbin/nginx","-t"]` | 2026-12-01 | 201, 200, 200 | no |
| `exec-t-invalid.json` | 29.2.1 | sha256:755983e0e0e5 | running, invalid; exec `X=["/usr/sbin/nginx","-t"]` | 2026-12-01 | 201, 200, 200 | no |
| `exec-version.json` | 29.2.1 | sha256:755983e0e0e5 | running; exec `X=["/usr/sbin/nginx","-v"]` | 2026-12-01 | 201, 200, 200 | no |
| `exec-env-bare-names.json` | 29.2.1 | sha256:755983e0e0e5 | running; exec `X=["/usr/bin/env"]`: the effective environment after the bare names unset their keys (A-8) | 2026-12-01 | 201, 200, 200 | no |
| `exec-start-upgrade.txt` | 29.2.1 | sha256:755983e0e0e5 | running; exec `X=["/usr/sbin/nginx","-v"]` started as moby's `ExecAttach` does: `C --http1.1 -H 'Connection: Upgrade' -H 'Upgrade: tcp' -X POST -d '{"Detach":false,"Tty":false}' $U/exec/<id>/start` | 2026-12-01 | 101 | no |
| `stat-nginx.txt` | 29.2.1 | sha256:755983e0e0e5 | running; `C --head "$U/containers/nginx/archive?path=/usr/sbin/nginx"` | 2026-12-01 | 200 | no |
| `stat-errorlog.txt` | 29.2.1 | sha256:755983e0e0e5 | running; `C --head "$U/containers/nginx/archive?path=/var/log/nginx/error.log"` (a symlink: lstat semantics) | 2026-12-01 | 200 | no |
| `stat-missing.txt` | 29.2.1 | sha256:755983e0e0e5 | running; `C --head "$U/containers/nginx/archive?path=/etc/nginx/nope"` | 2026-12-01 | 404 | no |
| `info-rootful.json` | 29.2.1 | sha256:755983e0e0e5 | `C $U/info` | 2026-12-01 | 200 | no |
| `info-rootless.json` | 29.2.1 | sha256:755983e0e0e5 | rootless Engine stand-in | 2026-12-01 | 200 | yes: edited from info-rootful.json, `SecurityOptions` with `name=rootless` and no `apparmor` |
| `info-userns.json` | 29.2.1 | sha256:755983e0e0e5 | userns-remap Engine stand-in | 2026-12-01 | 200 | yes: edited from info-rootful.json, `name=userns` appended to `SecurityOptions` |
| `logs-emerg.bin` | 29.2.1 | sha256:755983e0e0e5 | after the exit-1 start; `C "$U/containers/nginx/logs?stdout=1&stderr=1&tail=50"` | 2026-12-01 | 200 | no |
| `inspect-crashloop.jsonl` | 29.2.1 | sha256:755983e0e0e5 | invalid; `docker create --name nginx --restart unless-stopped -v /srv/nginx:/etc/nginx nginx:1.30.8`; `C -X POST $U/containers/nginx/start`; then `C $U/containers/nginx/json` every 100 ms (`sleep 0.1` between polls) for 5 s | 2026-12-01 | 200 | no |
| `start-restarting.txt` | 29.2.1 | sha256:755983e0e0e5 | the same crash loop, after the polls: an inspect read `restarting`, then `C -X POST $U/containers/nginx/start`, then an inspect read `restarting` again | 2026-12-01 | 304 | no |

## What the captures settle

- **A kill `HUP` of a paused container is accepted (204),** not refused:
  the Engine signals the frozen task, and nginx sees the signal when it is
  thawed (`kill-paused.txt`). Only a container that is not running answers
  409. The fake answers so, and delivers the `HUP` (its `onHUP`) on
  unpause.
- **A start while `restarting` is a 304** with an empty body: the Engine
  counts a restarting container as running (`State.Running` is true,
  moby `daemon/container/state.go` `SetRestarting`).
- **In a crash loop, `RestartCount` counts up when the container enters
  `restarting`,** at the exit, and `StartedAt` changes later, when it runs
  again. The backoff doubles from about 100 ms (113, 217, 417, 831 and 1619
  ms between an exit and the next start here), and each run lasted 55 to
  71 ms.
- **The exec environment** of `E` is `PATH`, `LC_ALL` and `HOME=/root`, in
  that order: every bare name unset its key, and `HOME` was added for
  user 0 (`exec-env-bare-names.json`).
- `Config.StopTimeout` is whole seconds (60) when set and absent otherwise.
- The official image's `Config.Env` holds `PATH`, `NGINX_VERSION`,
  `NJS_VERSION`, `NJS_RELEASE`, `ACME_VERSION`, `PKG_RELEASE` and
  `DYNPKG_RELEASE`.
