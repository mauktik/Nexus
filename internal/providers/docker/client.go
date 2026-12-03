// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/mauktik/nexus/internal/dockerengine"
	"github.com/mauktik/nexus/internal/problem"
	"github.com/mauktik/nexus/internal/providers/docker/spec"
)

// DefaultCallTimeout bounds every non-streaming Docker Engine call, so a
// hung daemon yields dependency-unavailable instead of pinning a goroutine
// (NFR-3). Image pull and log follow are exempt.
const DefaultCallTimeout = 30 * time.Second

// checkSocket accepts only the absolute path of a Unix socket on this host
// (CON-6). The construction is shared with the nginx provider's docker
// runtime (nginx-docker-runtime CON-3, D-11).
func checkSocket(socket string) error { return dockerengine.CheckSocket(socket) }

// newClient returns an Engine API client for the Unix socket. It does not
// connect until the first call.
func newClient(socket string) (*client.Client, error) { return dockerengine.NewClient(socket) }

// callCtx bounds one non-streaming Engine call by the call timeout.
func (p *Provider) callCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, p.timeout)
}

// engineError turns an Engine call's error into the problem the caller
// sees. A not-found becomes notFound; the caller's own cancellation is
// passed through for the Dispatcher to treat as a departed caller; anything
// else is dependency-unavailable naming the provider, with the cause logged
// and never sent.
func (p *Provider) engineError(ctx context.Context, err error, what string, notFound *problem.Error) error {
	switch {
	case notFound != nil && cerrdefs.IsNotFound(err):
		return notFound
	case ctx.Err() != nil:
		return ctx.Err()
	}
	p.log.Warn("Docker Engine call failed", "provider", spec.Name, "call", what, "error", err.Error())
	return unavailable(describe(err, p.timeout))
}

func unavailable(detail string) *problem.Error {
	return problem.New(problem.DependencyUnavailable, detail).With("provider", spec.Name)
}

// describe is a client-safe summary of an Engine error.
func describe(err error, timeout time.Duration) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("the Docker Engine did not answer within %s", timeout)
	case unreachable(err):
		return "the Docker Engine is not reachable"
	}
	return "the Docker Engine failed the request"
}

// unreachable reports whether err means the Engine could not be reached or
// did not answer in time, rather than that it answered with a failure.
func unreachable(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || client.IsErrConnectionFailed(err) || isDialError(err)
}

func isDialError(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) || errors.Is(err, os.ErrNotExist)
}

// reason is the preflight reason for a failed ping: what failed and where,
// with the innermost cause (such as "no such file or directory").
func reason(socket string, err error, timeout time.Duration) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("the Docker Engine at %s did not answer a ping within %s", socket, timeout)
	}
	cause := err
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		cause = op.Err
	}
	return fmt.Sprintf("the Docker Engine is not reachable at %s: %v", socket, cause)
}
