// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Package nginx is the nginx provider: it reports the host's packaged nginx
// service and lists and reads the site configuration files of one include
// directory. Its declarations live in the spec subpackage.
//
// The Provider runs inside nexusd, which on systemd is sandboxed with a
// read-only file system, so it only reads: the service state through
// svcctl, `nginx -v`, and lstat and reads of includeDir. It never writes
// includeDir and never runs `nginx -t`. Those run in detached operations,
// in the hidden `nexusd nginx-op` helper (Helper) outside the sandbox. The
// service, the binary and the directory come only from code and the
// root-owned configuration (CON-3), never from a request.
package nginx

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mauktik/nexus/internal/apitypes"
	"github.com/mauktik/nexus/internal/config"
	"github.com/mauktik/nexus/internal/def"
	"github.com/mauktik/nexus/internal/detach"
	"github.com/mauktik/nexus/internal/platform"
	"github.com/mauktik/nexus/internal/provider"
	"github.com/mauktik/nexus/internal/providers/nginx/spec"
	"github.com/mauktik/nexus/internal/svcctl"
)

// The keys of the preflight's details, reported in capabilities.
const (
	DetailInitSystem     = "initSystem"
	DetailService        = "service"
	DetailIncludeDir     = "includeDir"
	DetailIncludeSuffix  = "includeSuffix"
	DetailDisabledSuffix = "disabledSuffix"
	DetailVersion        = "version"
)

// Options configures New. Every nil seam means the real one.
type Options struct {
	Host   string       // Reported in every resource
	Logger *slog.Logger // Nil means slog.Default()
	// Platform is the host's init system and OS. Nil means
	// platform.Current().
	Platform *platform.Info
	// Services controls the nginx service. Nil means svcctl for Platform's
	// init system, each call bounded by stateTimeout.
	Services svcctl.Controller
	// Detach reports whether detached operations can run here. Nil means
	// detach.Available.
	Detach func() detach.Availability
	// Nginx is the nginx binary. Empty means DefaultNginx.
	Nginx string
	// Preflight replaces the real check. T0 contract tests, on hosts
	// without nginx, set it to serve the provider's routes.
	Preflight func(context.Context) provider.Status
	// DockerSocket returns providers.docker.socket in force, read each time
	// a docker-mode operation is prepared. Nil means the configuration
	// default. The docker provider need not be enabled (OQ-2).
	DockerSocket func() string
}

// Provider is the nginx provider.
type Provider struct {
	host      string
	log       *slog.Logger
	plat      platform.Info
	services  svcctl.Controller // Nil: built from plat per call
	detach    func() detach.Availability
	nginx     string
	preflight func(context.Context) provider.Status
	// dockerSocket is Options.DockerSocket, or the configuration default.
	dockerSocket func() string

	settings atomic.Pointer[Settings]
	opsDir   atomic.Pointer[string] // Operations' directories; set by UseOpsDir

	versions       versionCache
	versionTimeout time.Duration // VersionTimeout outside tests

	// rwBindWarned is the read-write include-directory bind preflightDocker
	// last warned about (SEC-3), so one warning is logged per bind, not one
	// per capability check.
	rwBindWarned atomic.Pointer[string]

	// executable is the nexusd that runs the helper: os.Executable outside
	// tests. afterPrepare, set only by tests, runs on the operation's
	// directory once input.json is written.
	executable   func() (string, error)
	afterPrepare func(dir string)
}

// New returns the provider with the default settings until Configure.
func New(opts Options) *Provider {
	p := &Provider{host: opts.Host, log: opts.Logger, services: opts.Services, detach: opts.Detach,
		nginx: opts.Nginx, preflight: opts.Preflight, dockerSocket: opts.DockerSocket, versionTimeout: VersionTimeout,
		executable: os.Executable}
	if p.log == nil {
		p.log = slog.Default()
	}
	if opts.Platform != nil {
		p.plat = *opts.Platform
	} else {
		p.plat = platform.Current()
	}
	if p.detach == nil {
		p.detach = detach.Available
	}
	if p.nginx == "" {
		p.nginx = DefaultNginx
	}
	if p.dockerSocket == nil {
		p.dockerSocket = func() string { return config.Default().Providers.Docker.Settings.Socket }
	}
	s := effectiveSettings(config.Default().Providers.Nginx.Settings, p.plat.OS)
	p.settings.Store(&s)
	return p
}

// Spec returns the declarations.
func (p *Provider) Spec() def.ProviderSpec { return spec.Spec() }

// Configure strictly decodes the nginx section and stores the effective
// settings, includeDir resolved, in one atomic swap. A section it refuses
// leaves the running settings as they were. The section's own checks (FR-2)
// are config.validate's, so validate-config reports them with locations.
func (p *Provider) Configure(decode func(into any) error) error {
	c := config.Default().Providers.Nginx.Settings
	if err := decode(&c); err != nil {
		return err
	}
	s := effectiveSettings(c, p.plat.OS)
	p.settings.Store(&s)
	return nil
}

// Settings returns the effective settings in force.
func (p *Provider) Settings() Settings { return *p.settings.Load() }

// UseOpsDir sets the directory of the operations' directories, where the
// detached operations keep their input and result. It implements
// provider.OpsDirUser.
func (p *Provider) UseOpsDir(dir string) { p.opsDir.Store(&dir) }

// controller is the service controller: the injected one, or svcctl for the
// host's init system with each call bounded by stateTimeout. Docker mode
// has none: its reads and admissions go to the Engine (dockerprovider.go),
// and a caller that reaches here in docker mode fails rather than reach the
// host's init system (FR-12).
func (p *Provider) controller(s Settings) (svcctl.Controller, error) {
	if s.docker() {
		return nil, errDockerNotYetSupported
	}
	if p.services != nil {
		return p.services, nil
	}
	return svcctl.New(p.plat.Init, svcctl.Options{Timeout: s.StateTimeout})
}

// includeDirTrust is why a directory with this owner and permission bits
// cannot be includeDir, or "" when it can: only root may own it or change it.
// Preflight checks the path with it, and openIncludeDir the directory every
// read and operation actually opens (CR-B24, SEC-8).
func includeDirTrust(path string, uid uint32, perm fs.FileMode) string {
	if uid != includeDirUID() {
		return fmt.Sprintf("includeDir %s is owned by uid %d, not by root: only root may own the directory nginx "+
			"includes (chown root %s)", path, uid, path)
	}
	if perm&0o022 != 0 {
		return fmt.Sprintf("includeDir %s (mode %#o) is writable by its group or by others: only root may change "+
			"the directory nginx includes (chmod go-w %s)", path, perm, path)
	}
	return ""
}

// unavailableStatus is a Preflight result of unavailable with the reason.
func unavailableStatus(format string, args ...any) provider.Status {
	return provider.Status{State: apitypes.ProviderUnavailable, Reason: fmt.Sprintf(format, args...)}
}

// Preflight reports the provider available only when, in order: the nginx
// binary is a regular executable file; detached operations can run, which
// every change needs; the init system knows the service; and includeDir is a
// directory itself, not a symlink to one (FR-2a), owned by root and not
// writable by its group or others (SEC-3). Each failure names what is
// missing. Nothing here is cached across calls, so a reload (SIGHUP) or a
// call-time re-check notices nginx installed after nexusd started. Docker
// mode checks neither the host's nginx binary nor its init system: it is
// preflightDocker (FR-12, FR-13).
func (p *Provider) Preflight(ctx context.Context) provider.Status {
	if p.preflight != nil {
		return p.preflight(ctx)
	}
	s := p.Settings()
	if s.docker() {
		return p.preflightDocker(ctx, s)
	}
	unavailable := unavailableStatus

	fi, err := os.Stat(p.nginx)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return unavailable("the nginx binary %s is missing: install the distribution's nginx package", p.nginx)
	case err != nil:
		return unavailable("the nginx binary %s cannot be checked: %v", p.nginx, err)
	case !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0:
		return unavailable("the nginx binary %s is not executable: it must be an executable regular file", p.nginx)
	}

	if a := p.detach(); !a.Available {
		return unavailable("nginx changes run only as detached operations: %s", a.Reason)
	}

	ctl, err := p.controller(s)
	if err != nil {
		return unavailable("nginx needs a supported init system: %v", err)
	}
	st, err := ctl.Status(ctx, s.Service)
	if err != nil {
		return unavailable("the state of service %s cannot be read from %s: %v", s.Service, ctl.Init(), err)
	}
	if !st.Known {
		return unavailable("service %s is not known to %s: install nginx's service, or set providers.nginx.service",
			s.Service, ctl.Init())
	}

	if ds, ok := includeDirStatus(s); !ok {
		return ds
	}

	return provider.Status{State: apitypes.ProviderEnabled, Details: map[string]any{
		DetailInitSystem:     string(ctl.Init()),
		DetailService:        s.Service,
		DetailIncludeDir:     s.IncludeDir,
		DetailIncludeSuffix:  s.IncludeSuffix,
		DetailDisabledSuffix: s.DisabledSuffix,
		DetailVersion:        p.versions.get(ctx, p.nginx, p.versionTimeout),
	}}
}

// includeDirStatus checks includeDir for Preflight, in either runtime: it
// must be a directory itself, not a symlink to one (FR-2a), owned by root
// and not writable by its group or others (SEC-3). On a failure it returns
// the unavailable status and false.
func includeDirStatus(s Settings) (provider.Status, bool) {
	unavailable := unavailableStatus
	di, err := os.Lstat(s.IncludeDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return unavailable("includeDir %s does not exist", s.IncludeDir), false
	case err != nil:
		return unavailable("includeDir %s cannot be checked: %v", s.IncludeDir, err), false
	case di.Mode()&fs.ModeSymlink != 0:
		return unavailable("includeDir %s is a symlink: it must be the directory itself", s.IncludeDir), false
	case !di.IsDir():
		return unavailable("includeDir %s is not a directory", s.IncludeDir), false
	}
	// Whoever can change includeDir can swap what a root helper reads and
	// renames in it between its checks and its changes, so it must be root's
	// alone. The provider is unavailable otherwise (reads included), which
	// names the directory and what to fix, rather than refusing each
	// operation separately.
	if st, ok := di.Sys().(*syscall.Stat_t); ok {
		if reason := includeDirTrust(s.IncludeDir, st.Uid, di.Mode().Perm()); reason != "" {
			return unavailable("%s", reason), false
		}
	}
	return provider.Status{}, true
}

// Bindings binds the synchronous reads and the nine detached operations.
func (p *Provider) Bindings() []provider.Binding {
	return []provider.Binding{
		provider.Sync(spec.Status, p.status),
		provider.Sync(spec.List, p.list),
		provider.Sync(spec.Get, p.get),
		provider.Sync(spec.Content, p.content),
		p.testBinding(),
		p.lifecycleBinding(spec.Start, actionStart, nil),
		p.lifecycleBinding(spec.Stop, actionStop, nil),
		p.lifecycleBinding(spec.Restart, actionRestart, nil),
		p.lifecycleBinding(spec.Reload, actionReload, p.admitReload),
		p.toggleBinding(spec.Enable, actionEnable),
		p.toggleBinding(spec.Disable, actionDisable),
		writeBinding(p, spec.Add, actionAdd, addRequest),
		writeBinding(p, spec.Update, actionUpdate, updateRequest),
	}
}
