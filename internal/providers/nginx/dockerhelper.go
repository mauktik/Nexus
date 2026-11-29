// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

package nginx

import (
	"context"
	"io"
)

// dockerEnv is the docker-mode part of a helper env: env.docker is nil in
// host mode, and every docker branch tests it.
type dockerEnv struct {
	// unsupported is the phase gate (FR-12): why feature ("reload",
	// "shadow") cannot run yet with runtime docker, or "" once it ships.
	unsupported func(feature string) string
	// close releases what the env holds. runAction calls it once the action
	// is done.
	close func()
}

// newDockerEnv builds the env of a docker-mode operation. Until the docker
// runtime ships it fails closed: the service control, the config test and
// the shadow test fail every call, and every feature is unsupported. It
// never builds a host component (svcctl.New, nginxBin, shadowBin), so no
// docker operation can reach the host's init system or nginx.
func newDockerEnv(_ helperInput, out io.Writer) (env, error) {
	d := &dockerEnv{
		unsupported: func(string) string { return dockerNotYetSupported + "; nothing was changed" },
		close:       func() {},
	}
	return env{nginx: unsupportedTester{}, shadow: unsupportedShadow{},
		svc: noController{init: dockerInit, err: errDockerNotYetSupported}, proc: HostProcReader(), out: out,
		docker: d}, nil
}

// newDockerShadowTester is the docker mode's shadow tester, which runAction
// chooses when an env has none. Until the docker shadow test ships it
// refuses every test.
func newDockerShadowTester(string, helperInput, io.Writer, *dockerEnv) ShadowTester {
	return unsupportedShadow{}
}

// unsupportedTester is the docker mode's config test until it ships.
type unsupportedTester struct{}

func (unsupportedTester) Test(context.Context) (TestOutput, error) {
	return TestOutput{}, errDockerNotYetSupported
}

// unsupportedShadow is the docker mode's shadow test until it ships.
type unsupportedShadow struct{}

func (unsupportedShadow) Test(context.Context, string, string) (TestOutput, error) {
	return TestOutput{}, errDockerNotYetSupported
}
