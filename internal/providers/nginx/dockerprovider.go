// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"context"
	"fmt"
	"path"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/mauktik/nexus/internal/apitypes"
	"github.com/mauktik/nexus/internal/problem"
	"github.com/mauktik/nexus/internal/provider"
	"github.com/mauktik/nexus/internal/providers/nginx/spec"
	"github.com/mauktik/nexus/internal/svcctl"
)

// The nexusd side of docker mode: the capability check (FR-13), the status
// read (FR-7) and the reload admission (FR-9). Each opens its own Engine
// client on the socket in force, closes it before it returns, and leaves
// nothing running (NFR-6). None of them pins the container: a read resolves
// container.name on every call (FR-5), and none reaches the host's init
// system or nginx (FR-12).

// readEngine is a client of the Docker Engine at socket for one read. The
// caller closes it.
func readEngine(socket string) (engineAPI, error) {
	eng, err := newEngine(socket)
	if err != nil {
		return nil, fmt.Errorf("the Docker Engine at %s cannot be used: %v", socket, err)
	}
	return eng, nil
}

// readTarget is container.name for one read: unpinned, each inspect
// bounded by stateTimeout.
func readTarget(eng engineAPI, s Settings) *dockerTarget {
	return &dockerTarget{eng: eng, name: s.Container.Name, timeout: s.StateTimeout}
}

// noContainer is why a container the Engine answered 404 for cannot be
// used.
func noContainer(s Settings, socket string) string {
	return fmt.Sprintf("container %s does not exist on the Docker Engine at %s: create it, or set "+
		"providers.nginx.container.name", containerName(s.Container.Name), socket)
}

// usernsUnsupported is the CON-5 clause every rootless or userns refusal
// ends with.
const usernsUnsupported = "rootless Docker and user-namespace remapping are not supported"

// usernsOption is the first of the Engine's security options that means
// rootless Docker or userns-remap (name=rootless, name=userns; A-19), or "".
func usernsOption(opts []string) string {
	for _, o := range opts {
		name, _, _ := strings.Cut(o, ",")
		if name == "name=rootless" || name == "name=userns" {
			return name
		}
	}
	return ""
}

// paused reports whether the inspect shows a paused container, which FR-4
// maps to unknown and FR-13 item 3 still accepts.
func paused(r container.InspectResponse) bool {
	return r.State != nil && (r.State.Status == container.StatePaused || r.State.Paused)
}

// preflightDocker is Preflight in docker mode (Data Flow 3). It checks, in
// the order of FR-13, and each failure gives one reason:
//  1. the Engine answers a ping on the socket;
//  2. the Engine is neither rootless nor userns-remapped (CON-5);
//  3. the container exists, its state maps to something other than
//     unknown (paused aside), and its UsernsMode is "" or host (CON-5);
//  4. a bind mount of the container covers includeDir at
//     container.includeDir (mountCoverage);
//  5. the host includeDir passes the host checks (includeDirStatus);
//  6. detached operations can run;
//  7. when the container is running, container.nginx is an executable
//     regular file in it, by the Engine's stat (D-1): nexusd's sandbox
//     cannot read /proc/<pid>/root (A-16). A stopped container skips it.
//
// Every Engine call shares one stateTimeout deadline. Nothing is cached
// between calls, and nothing runs in the container: the version detail is
// the cached one for the binary the stat names, or "" (A-21).
func (p *Provider) preflightDocker(ctx context.Context, s Settings) provider.Status {
	socket := p.dockerSocket()
	name := containerName(s.Container.Name)
	eng, err := readEngine(socket)
	if err != nil {
		return unavailableStatus("%v", err)
	}
	defer func() { _ = eng.Close() }()
	ctx, cancel := context.WithTimeout(ctx, s.StateTimeout)
	defer cancel()

	if _, err := engineCall(ctx, func(ctx context.Context) (client.PingResult, error) {
		return eng.Ping(ctx, client.PingOptions{})
	}); err != nil {
		return unavailableStatus("%s", engineReason(socket, err, s.StateTimeout))
	}

	info, err := engineCall(ctx, func(ctx context.Context) (client.SystemInfoResult, error) {
		return eng.Info(ctx, client.InfoOptions{})
	})
	if err != nil {
		return unavailableStatus("%s", engineReason(socket, err, s.StateTimeout))
	}
	if opt := usernsOption(info.Info.SecurityOptions); opt != "" {
		return unavailableStatus("the Docker Engine at %s reports %s: %s", socket, opt, usernsUnsupported)
	}

	t := readTarget(eng, s)
	r, err := t.Inspect(ctx)
	switch {
	case cerrdefs.IsNotFound(err):
		return unavailableStatus("%s", noContainer(s, socket))
	case err != nil:
		return unavailableStatus("container %s cannot be inspected: %s", name,
			engineReason(socket, err, s.StateTimeout))
	}
	if r.HostConfig != nil && r.HostConfig.UsernsMode != "" && !r.HostConfig.UsernsMode.IsHost() {
		return unavailableStatus("container %s runs with UsernsMode %q: %s", name, string(r.HostConfig.UsernsMode),
			usernsUnsupported)
	}
	st := dockerStatus(r)
	if st.State == svcctl.Unknown && !paused(r) {
		return unavailableStatus("container %s is in a state nexus does not recognize (docker: %s)", name, st.Raw)
	}

	if ok, reason := mountCoverage(r.Mounts, s.IncludeDir, s.Container.IncludeDir); !ok {
		return unavailableStatus("no mount of container %s %s", name, reason)
	}

	if ds, ok := includeDirStatus(s); !ok {
		return ds
	}
	if rw, bind := includeBindWritable(r.Mounts, s.IncludeDir, s.Container.IncludeDir); rw {
		p.warnWritableBind(name, bind, s.IncludeDir)
	}

	if a := p.detach(); !a.Available {
		return unavailableStatus("nginx changes run only as detached operations: %s", a.Reason)
	}

	version := ""
	if st.State == svcctl.Running {
		stat, err := engineCall(ctx, func(ctx context.Context) (client.ContainerStatPathResult, error) {
			return eng.ContainerStatPath(ctx, r.ID, client.ContainerStatPathOptions{Path: s.Container.Nginx})
		})
		mode := stat.Stat.Mode
		switch {
		case cerrdefs.IsNotFound(err):
			return unavailableStatus("the nginx binary %s does not exist in container %s: set "+
				"providers.nginx.container.nginx to the binary's path in the container", s.Container.Nginx, name)
		case err != nil:
			return unavailableStatus("the nginx binary %s in container %s cannot be checked: %s", s.Container.Nginx,
				name, engineReason(socket, err, s.StateTimeout))
		case !mode.IsRegular():
			return unavailableStatus("the nginx binary %s in container %s is not a regular file (mode %s): "+
				"container.nginx must name the binary itself", s.Container.Nginx, name, mode)
		case mode.Perm()&0o111 == 0:
			return unavailableStatus("the nginx binary %s in container %s is not executable (mode %s)",
				s.Container.Nginx, name, mode)
		}
		version = p.versions.cached(statKey(s.Container.Nginx, stat.Stat))
	}

	return provider.Status{State: apitypes.ProviderEnabled, Details: map[string]any{
		DetailInitSystem:     string(dockerInit),
		DetailService:        s.Service,
		DetailIncludeDir:     s.IncludeDir,
		DetailIncludeSuffix:  s.IncludeSuffix,
		DetailDisabledSuffix: s.DisabledSuffix,
		DetailVersion:        version,
	}}
}

// mountCoverage reports whether mounts make hostDir (the host includeDir)
// the container's ctrDir (container.includeDir), FR-13 item 4. The mount
// that decides what ctrDir is, is the one with the longest Destination
// equal to ctrDir or a parent of it: a mount below ctrDir does not shadow
// it, and one between it and a parent bind does. That mount must be a bind
// whose Source is hostDir or a parent of it ("/" included), with ctrDir at
// the same relative path under its Destination. A read-only bind covers
// (ASM-2). Paths are compared cleaned, not resolved (A-18).
//
// The reason completes "no mount of container <name> …": it names both
// directories, lists the container's bind mounts as Source -> Destination,
// and says why the deciding mount, if any, does not cover.
func mountCoverage(mounts []container.MountPoint, hostDir, ctrDir string) (ok bool, reason string) {
	hostDir, ctrDir = path.Clean(hostDir), path.Clean(ctrDir)
	var top *container.MountPoint
	for i := range mounts {
		m := &mounts[i]
		if beneath(ctrDir, path.Clean(m.Destination)) &&
			(top == nil || len(path.Clean(m.Destination)) > len(path.Clean(top.Destination))) {
			top = m
		}
	}
	var why string
	switch {
	case top == nil:
		why = fmt.Sprintf("no mount holds %s", ctrDir)
	case top.Type != mount.TypeBind:
		why = fmt.Sprintf("%s is under a %s mount at %s, not a bind", ctrDir, top.Type, top.Destination)
	default:
		src := path.Clean(top.Source)
		if rel, in := relBeneath(hostDir, src); in && ctrDir == path.Join(path.Clean(top.Destination), rel) {
			return true, ""
		}
		why = fmt.Sprintf("%s is under the bind %s -> %s, which does not place %s there", ctrDir, top.Source,
			top.Destination, hostDir)
	}
	var binds []string
	for _, m := range mounts {
		if m.Type == mount.TypeBind {
			binds = append(binds, m.Source+" -> "+m.Destination)
		}
	}
	list := "it has no bind mounts"
	if len(binds) > 0 {
		list = "its bind mounts: " + strings.Join(binds, ", ")
	}
	return false, fmt.Sprintf("covers includeDir %s at %s; %s (%s)", hostDir, ctrDir, list, why)
}

// includeBindWritable reports whether the container can write the host
// includeDir through a read-write bind, and names each such bind as
// Source -> Destination, comma-separated. Two kinds count: the mount that
// decides what ctrDir is (mountCoverage's choice: the longest Destination
// that is ctrDir or a parent), and any other read-write bind whose Source is
// hostDir or a parent of it, mounted anywhere in the container (SEC-6): a
// read-only deciding bind does not stop container root from writing the same
// host directory through that other bind.
func includeBindWritable(mounts []container.MountPoint, hostDir, ctrDir string) (rw bool, binds string) {
	hostDir, ctrDir = path.Clean(hostDir), path.Clean(ctrDir)
	var top *container.MountPoint
	for i := range mounts {
		m := &mounts[i]
		if beneath(ctrDir, path.Clean(m.Destination)) &&
			(top == nil || len(path.Clean(m.Destination)) > len(path.Clean(top.Destination))) {
			top = m
		}
	}
	var names []string
	seen := map[*container.MountPoint]bool{}
	add := func(m *container.MountPoint) {
		if !seen[m] {
			seen[m] = true
			names = append(names, m.Source+" -> "+m.Destination)
		}
	}
	if top != nil && top.RW {
		add(top)
	}
	for i := range mounts {
		m := &mounts[i]
		if _, covers := relBeneath(hostDir, path.Clean(m.Source)); m.Type == mount.TypeBind && m.RW && covers {
			add(m)
		}
	}
	return len(names) > 0, strings.Join(names, ", ")
}

// warnWritableBind logs, once per bind, that the container's root can write
// the host includeDir through a read-write bind (SEC-3, SEC-6: the bind may
// be any mount of includeDir or a parent of it). It does not make the
// provider unavailable: docs/nginx.md recommends `:ro`, and nexus writes on
// the host side either way.
func (p *Provider) warnWritableBind(name, bind, includeDir string) {
	key := name + " " + bind
	if last := p.rwBindWarned.Load(); last != nil && *last == key {
		return
	}
	p.rwBindWarned.Store(&key)
	p.log.Warn("the nginx container's include-directory bind is read-write: the container's root can create, "+
		"replace and change files in the host includeDir, which the root-only check on the host cannot see; "+
		"bind it read-only (:ro)", "container", name, "bind", bind, "includeDir", includeDir)
}

// beneath reports whether p is dir or lies under it; both are clean.
func beneath(p, dir string) bool {
	return p == dir || dir == "/" || strings.HasPrefix(p, dir+"/")
}

// relBeneath is p's path relative to dir when p is dir or lies under it;
// both are clean.
func relBeneath(p, dir string) (string, bool) {
	switch {
	case p == dir:
		return ".", true
	case dir == "/":
		return strings.TrimPrefix(p, "/"), true
	case strings.HasPrefix(p, dir+"/"):
		return p[len(dir)+1:], true
	}
	return "", false
}

// statKey is the version cache's key for container.nginx: its path and the
// Engine's stat of it in the container.
func statKey(nginx string, st container.PathStat) binaryKey {
	return binaryKey{path: nginx, size: st.Size, mtime: st.Mtime}
}

// cached is the version cached for key, or "": it runs nothing.
func (c *versionCache) cached(key binaryKey) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.have && c.key == key {
		return c.version
	}
	return ""
}

// statusDocker is status in docker mode (Data Flow 2): the container's
// state, since and main PID (FR-4), the service named by the container
// (OQ-4), the host includeDir, and the version. The inspect and the stat
// of container.nginx share one stateTimeout deadline, as the host's state
// read has one. The version is the cache's for the stat's key; on a miss it
// runs `nginx -v` by exec only while the container is running, and a
// stopped container with nothing cached reports "" (A-21).
func (p *Provider) statusDocker(ctx context.Context, s Settings) (apitypes.List[spec.Service], error) {
	var none apitypes.List[spec.Service]
	socket := p.dockerSocket()
	eng, err := readEngine(socket)
	if err != nil {
		return none, unavailable(err.Error())
	}
	defer func() { _ = eng.Close() }()
	t := readTarget(eng, s)
	sctx, cancel := context.WithTimeout(ctx, s.StateTimeout)
	defer cancel()
	st, err := dockerController{t: t, stateTimeout: s.StateTimeout}.Status(sctx, s.Service)
	if err != nil {
		p.log.Warn("reading the nginx container's state failed", "container", s.Service, "error", err.Error())
		return none, unavailable(fmt.Sprintf("the state of container %s cannot be read: %s", s.Service,
			engineReason(socket, err, s.StateTimeout)))
	}
	if !st.Known {
		return none, unavailable(noContainer(s, socket))
	}
	props := spec.ServiceProperties{
		State:          string(st.State),
		Since:          st.Since,
		Version:        p.dockerVersion(ctx, sctx, s, t, st.State == svcctl.Running),
		InitSystem:     string(dockerInit),
		Service:        s.Service,
		IncludeDir:     s.IncludeDir,
		IncludeSuffix:  s.IncludeSuffix,
		DisabledSuffix: s.DisabledSuffix,
	}
	if st.MainPID > 0 {
		pid := st.MainPID
		props.MainPID = &pid
	}
	svc := apitypes.NewResource(p.host, spec.Name, spec.ServiceResourceType, s.Service, props)
	return apitypes.List[spec.Service]{Items: []spec.Service{svc}}, nil
}

// dockerVersion is container.nginx's version for status: keyed by the
// Engine's stat of it (bounded by sctx), from the cache, or by `nginx -v`
// in the container (bounded as the host's) when running. A failed stat
// gives "".
func (p *Provider) dockerVersion(ctx, sctx context.Context, s Settings, t *dockerTarget, running bool) string {
	last, _ := t.lastInspect()
	stat, err := engineCall(sctx, func(ctx context.Context) (client.ContainerStatPathResult, error) {
		return t.eng.ContainerStatPath(ctx, last.ID, client.ContainerStatPathOptions{Path: s.Container.Nginx})
	})
	if err != nil {
		p.log.Debug("no version for the nginx container: its binary cannot be checked", "container", s.Service,
			"nginx", s.Container.Nginx, "error", err.Error())
		return ""
	}
	key := statKey(s.Container.Nginx, stat.Stat)
	if !running {
		return p.versions.cached(key)
	}
	x := execTester{t: t, nginx: s.Container.Nginx, testTimeout: s.TestTimeout}
	return p.versions.getWith(ctx, key, p.versionTimeout, x.Version)
}

// admitReloadDocker is admitReload in docker mode (FR-9): the container's
// state, read through an unpinned dockerController, must map to running.
// Paused maps to unknown (FR-4), so a paused container is refused here,
// before any operation exists, and no HUP can be held for it (A-52). The
// helper's reload checks again before its signal (D-14, D-15).
func (p *Provider) admitReloadDocker(ctx context.Context, s Settings) error {
	socket := p.dockerSocket()
	eng, err := readEngine(socket)
	if err != nil {
		return unavailable(err.Error())
	}
	defer func() { _ = eng.Close() }()
	st, err := dockerController{t: readTarget(eng, s), stateTimeout: s.StateTimeout}.Status(ctx, s.Service)
	switch {
	case err != nil:
		return unavailable(fmt.Sprintf("the state of container %s cannot be read: %s", s.Service,
			engineReason(socket, err, s.StateTimeout)))
	case !st.Known:
		return unavailable(noContainer(s, socket))
	case st.State != svcctl.Running:
		return problem.New(problem.NginxNotRunning, fmt.Sprintf("nginx's container %s is %s (docker: %s), so "+
			"there is nothing to reload: a reload never starts nginx; start it instead", s.Service, st.State,
			st.Raw)).With("state", string(st.State))
	}
	return nil
}
