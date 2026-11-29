// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"errors"
	"strings"

	"github.com/mauktik/nexus/internal/config"
	"github.com/mauktik/nexus/internal/platform"
)

// The runtimes of providers.nginx.runtime: nginx on the host under its init
// system, or one standalone container through the Docker Engine.
const (
	RuntimeHost   = config.NginxRuntimeHost
	RuntimeDocker = config.NginxRuntimeDocker
)

// dockerInit is the "init system" docker mode reports and writes into
// input.json: the Docker Engine controls the container.
const dockerInit = platform.InitSystem("docker")

// dockerNotYetSupported is why every docker-mode path refuses until the
// runtime ships (FR-12): the nexusd side reports it, and the helper's
// docker env fails every call with it.
const dockerNotYetSupported = "runtime: docker is not yet supported by this nexusd"

var errDockerNotYetSupported = errors.New(dockerNotYetSupported)

// containerName is a container name with one leading "/" stripped: Docker
// treats "/nginx" and "nginx" as the same name, and the service and the
// resource ID never carry the slash (A-22).
func containerName(name string) string { return strings.TrimPrefix(name, "/") }

// docker reports whether nginx runs as a container.
func (s Settings) docker() bool { return s.Runtime == RuntimeDocker }

// nginxPath is the nginx binary the operations run: container.nginx inside
// the container in docker mode, else the host binary.
func (p *Provider) nginxPath(s Settings) string {
	if s.docker() {
		return s.Container.Nginx
	}
	return p.nginx
}
