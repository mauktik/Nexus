// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/mauktik/nexus/internal/dockerengine"
	"github.com/mauktik/nexus/internal/svcctl"
)

// engineAPI is the part of the moby client the docker runtime calls. It
// has no create, remove, pull, rename or update call (OOS-1), so the
// runtime cannot make or replace a container.
//
// It has no ContainerKill either (D-15, CON-4 as amended): docker mode
// sends no signal through the Engine. Every Engine kill marks the container
// stopped by hand, so --restart unless-stopped would no longer restart it
// (A-53). The reload is a SIGHUP the helper sends to the identified master
// by pidfd. Without the method no code holding an engineAPI can send an
// Engine kill, and the compiler enforces it. The fake Engine keeps its
// captured kill answers as fidelity only (TC-22).
type engineAPI interface {
	Ping(context.Context, client.PingOptions) (client.PingResult, error)
	Info(context.Context, client.InfoOptions) (client.SystemInfoResult, error)
	ContainerInspect(context.Context, string, client.ContainerInspectOptions) (client.ContainerInspectResult, error)
	ContainerStart(context.Context, string, client.ContainerStartOptions) (client.ContainerStartResult, error)
	ContainerStop(context.Context, string, client.ContainerStopOptions) (client.ContainerStopResult, error)
	ContainerRestart(context.Context, string, client.ContainerRestartOptions) (client.ContainerRestartResult, error)
	ContainerLogs(context.Context, string, client.ContainerLogsOptions) (client.ContainerLogsResult, error)
	ContainerStatPath(context.Context, string, client.ContainerStatPathOptions) (client.ContainerStatPathResult, error)
	ExecCreate(context.Context, string, client.ExecCreateOptions) (client.ExecCreateResult, error)
	ExecAttach(context.Context, string, client.ExecAttachOptions) (client.ExecAttachResult, error)
	ExecInspect(context.Context, string, client.ExecInspectOptions) (client.ExecInspectResult, error)
	Close() error
}

var _ engineAPI = (*client.Client)(nil)

// newEngine returns a client of the Engine at socket, built by the
// construction the docker provider uses (CON-3, D-11). It does not connect.
// On error it returns a nil interface, never one holding a nil
// *client.Client (F8), so a caller's `eng != nil` check means a client.
func newEngine(socket string) (engineAPI, error) {
	c, err := dockerengine.NewClient(socket)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// engineCall is the one way the runtime makes an Engine call: it tracks
// ctx (dockerengine.Track) and classifies the call's error with engineErr.
// The only call outside it is ExecAttach's hijack, which dials on its own.
func engineCall[T any](ctx context.Context, call func(context.Context) (T, error)) (T, error) {
	ctx, d := dockerengine.Track(ctx)
	v, err := call(ctx)
	return v, engineErr(err, d)
}

// notDelivered is an Engine error the Engine cannot have acted on. Its text
// is the error's own, and it matches both svcctl.ErrNotStarted and the
// error it wraps, so cerrdefs still classifies it.
type notDelivered struct{ err error }

func (e notDelivered) Error() string   { return e.err.Error() }
func (e notDelivered) Unwrap() []error { return []error{svcctl.ErrNotStarted, e.err} }

// engineErr classifies an Engine call's error (FR-4, F6), in this order:
//  1. a context error is passed through as is: its delivery is unknown;
//  2. the Engine's 404 or 409 answer wraps svcctl.ErrNotStarted: the Engine
//     refused it, so nothing was done;
//  3. with d non-nil and !d.Connected(), the request never reached a
//     connection to the Engine (an absent, refused or unreadable socket,
//     or a write that failed on a pooled connection the Engine had closed),
//     so it wraps ErrNotStarted;
//  4. anything else, a nil d included, is returned as is: possibly
//     delivered. That is a 5xx, and a transport error after the request was
//     written, such as a reset or an EOF before the answer, which cannot be
//     told from a drop after the effect.
//
// moby's connection-failed predicate cannot decide delivery: moby wraps
// errors after the request was sent in the same type (A-39).
func engineErr(err error, d *dockerengine.Delivery) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		return err
	case cerrdefs.IsNotFound(err) || cerrdefs.IsConflict(err):
		return notDelivered{err}
	case d != nil && !d.Connected():
		return notDelivered{err}
	}
	return err
}

// engineReason is the client-safe text of an Engine call's error, for
// preflight and the reads: it names the socket, and the bound when the
// Engine did not answer within it. The Engine's message is quoted only for
// its 404 and 409 answers; the body of any other error answer is logged by
// the caller, never sent.
func engineReason(socket string, err error, timeout time.Duration) string {
	var transport *url.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("the Docker Engine at %s did not answer within %s", socket, timeout)
	case errors.Is(err, context.Canceled):
		return fmt.Sprintf("the call to the Docker Engine at %s was cancelled", socket)
	case cerrdefs.IsNotFound(err) || cerrdefs.IsConflict(err):
		return fmt.Sprintf("the Docker Engine at %s refused the request: %v", socket, err)
	case errors.Is(err, svcctl.ErrNotStarted):
		return fmt.Sprintf("the Docker Engine is not reachable at %s", socket)
	case errors.As(err, &transport):
		return fmt.Sprintf("the connection to the Docker Engine at %s ended before it answered", socket)
	}
	return fmt.Sprintf("the Docker Engine at %s failed the request", socket)
}
