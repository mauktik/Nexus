// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Package dockerengine builds the Docker Engine API client that the docker
// and nginx providers share, so there is one construction of it
// (nginx-docker-runtime CON-3, D-11), and traces whether a call's request
// reached the Engine. It imports only the moby client and the standard
// library, so neither provider depends on the other.
package dockerengine

import (
	"context"
	"fmt"
	"net/http/httptrace"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/moby/moby/client"
)

// socketKey is the configuration key named by a socket error.
const socketKey = "providers.docker.socket"

// CheckSocket accepts only the absolute path of a Unix socket on this host
// (CON-6): never a TCP address, an http URL or a relative path, so the
// Docker API is never reached over the network.
func CheckSocket(socket string) error {
	switch {
	case socket == "":
		return fmt.Errorf("%s: is required", socketKey)
	case strings.Contains(socket, "://"):
		return fmt.Errorf("%s: must be the absolute path of the Docker Engine's Unix socket, not a URL; got %q",
			socketKey, socket)
	case !filepath.IsAbs(socket):
		return fmt.Errorf("%s: must be the absolute path of the Docker Engine's Unix socket; got %q", socketKey, socket)
	case strings.ContainsRune(socket, 0):
		return fmt.Errorf("%s: must not contain a NUL byte", socketKey)
	}
	return nil
}

// NewClient returns an Engine API client for the Unix socket. moby/client
// negotiates the API version on its first request by default
// (client_options.go: WithAPIVersionNegotiation is deprecated as a no-op in
// v0.6.2), and no fixed version is set, so it works with any daemon at or
// above client.MinAPIVersion. It does not connect until the first call.
func NewClient(socket string) (*client.Client, error) {
	if err := CheckSocket(socket); err != nil {
		return nil, err
	}
	c, err := client.New(client.WithHost("unix://" + filepath.Clean(socket)))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", socketKey, err)
	}
	return c, nil
}

// Delivery records whether the last request made with a Track context was
// handed to a connection to the Engine. It is safe for concurrent use.
type Delivery struct{ connected atomic.Bool }

// Connected reports whether the last request made with the tracked context
// was written to a connection the transport obtained. False means the
// Engine cannot have received it: the dial failed (an absent, refused or
// unreadable socket), or the write failed and net/http's retry of an
// unwritten request then failed to dial.
func (d *Delivery) Connected() bool { return d.connected.Load() }

// Track returns ctx with an httptrace.ClientTrace whose GetConn clears d's
// flag and whose WroteRequest sets it when its Err is nil (F24). GotConn is
// not used: it also fires for a pooled connection the Engine has already
// closed (A-39).
//
// GetConn fires once per attempt, so moby's version negotiation Ping, made
// with the same ctx before the call, does not leak into the call's answer.
// WroteRequest fires once the request is written into the transport's
// buffer, before that buffer is flushed (go1.26.11 net/http, request.go
// Request.write and transport.go persistConn.writeLoop). A flush that fails
// with nothing written on a reused connection is retried by net/http
// (nothingWrittenError) when the request has no body or a rewindable one, as
// every moby request has; the retry's GetConn clears the flag, so a failed
// redial reports false. A request whose bytes reached the kernel, and one
// whose failed flush was not retried, report true: possibly delivered, the
// safe direction.
func Track(ctx context.Context) (context.Context, *Delivery) {
	d := &Delivery{}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { d.connected.Store(false) },
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				d.connected.Store(true)
			}
		},
	}), d
}
