// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package daemon

import (
	"log/slog"

	"github.com/mauktik/nexus/internal/config"
	"github.com/mauktik/nexus/internal/core"
	"github.com/mauktik/nexus/internal/provider"
	"github.com/mauktik/nexus/internal/providers/apt"
	"github.com/mauktik/nexus/internal/providers/docker"
	hostprov "github.com/mauktik/nexus/internal/providers/host"
	"github.com/mauktik/nexus/internal/providers/nexusd"
	"github.com/mauktik/nexus/internal/providers/nginx"
	"github.com/mauktik/nexus/internal/providers/pihole"
	"github.com/mauktik/nexus/internal/providers/scripts"
	"github.com/mauktik/nexus/internal/providers/services"
	storageprov "github.com/mauktik/nexus/internal/providers/storage"
)

// builtinProviders returns the providers compiled into nexusd, for host,
// logging to log. This is a composition root: adding a provider adds one
// line here (D-1). The docker provider is built first: nginx's docker
// runtime reads the Docker socket in force from it, whether or not it is
// enabled (OQ-2).
func builtinProviders(host string, log *slog.Logger) []provider.Provider {
	dk := docker.New(docker.Options{Host: host, Logger: log})
	return []provider.Provider{
		dk,
		apt.New(apt.Options{Host: host, Logger: log}),
		scripts.New(scripts.Options{Host: host}),
		nginx.New(nginx.Options{Host: host, Logger: log, DockerSocket: func() string { return dk.Settings().Socket }}),
		nexusd.New(nexusd.Options{Host: host}),
		pihole.New(pihole.Options{Host: host, Logger: log}),
		hostprov.New(hostprov.Options{Host: host, Logger: log}),
		services.New(services.Options{Host: host, Logger: log}),
		storageprov.New(storageprov.Options{Host: host, Logger: log}),
	}
}

// providerConfigs maps each provider name to its configuration section.
func providerConfigs(cfg *config.Config) map[string]core.ProviderConfig {
	p := cfg.Providers
	return map[string]core.ProviderConfig{
		"docker":   {Enabled: p.Docker.Settings.Enabled, Decode: p.Docker.Decode},
		"apt":      {Enabled: p.Apt.Settings.Enabled, Decode: p.Apt.Decode},
		"scripts":  {Enabled: p.Scripts.Settings.Enabled, Decode: p.Scripts.Decode},
		"nginx":    {Enabled: p.Nginx.Settings.Enabled, Decode: p.Nginx.Decode},
		"nexusd":   {Enabled: p.Nexusd.Settings.Enabled, Decode: p.Nexusd.Decode},
		"pihole":   {Enabled: p.Pihole.Settings.Enabled, Decode: p.Pihole.Decode},
		"host":     {Enabled: p.Host.Settings.Enabled, Decode: p.Host.Decode},
		"services": {Enabled: p.Services.Settings.Enabled, Decode: p.Services.Decode},
		"storage":  {Enabled: p.Storage.Settings.Enabled, Decode: p.Storage.Decode},
	}
}
