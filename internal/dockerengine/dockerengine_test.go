// SPDX-FileCopyrightText: 2026 Mauktik Gandhi
// SPDX-License-Identifier: Apache-2.0

// Tests of planning/nginx-docker-runtime/test-cases.md TC-104, TC-105 and
// TC-106 (WI 2.1).

package dockerengine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

// baseCommit is the feature branch's base, where the docker provider still
// held the construction (nginx-docker-runtime TC-104).
const baseCommit = "7484c04a14c857115a306e81d3ba3e1fd8ef489d"

// The sockets of nginx-docker-runtime TC-18, each refused by CheckSocket.
var badSockets = []string{"", "run/docker.sock", "unix:///run/docker.sock", "tcp://127.0.0.1:2375", "/run/do\x00cker.sock"}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// funcDecl returns the declaration of name in the parsed file.
func funcDecl(t *testing.T, f *ast.File, name string) *ast.FuncDecl {
	t.Helper()
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == name {
			return fd
		}
	}
	t.Fatalf("no func %s", name)
	return nil
}

func printNode(t *testing.T, fset *token.FileSet, n ast.Node) string {
	t.Helper()
	var b bytes.Buffer
	if err := printer.Fprint(&b, fset, n); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// nginx-docker-runtime TC-104: dockerengine holds the docker provider's construction, moved
// unchanged, and the docker provider delegates to it
// Owner WI 2.1. Type: unit. Requirements: CON-3, FR-3, OOS-2 (D-11).
func TestConstructionMovedUnchanged(t *testing.T) {
	// Step 1: every bad socket fails naming the key; a valid one connects to nothing.
	for _, s := range badSockets {
		if err := CheckSocket(s); err == nil || !strings.Contains(err.Error(), socketKey) {
			t.Errorf("CheckSocket(%q) = %v; want an error naming %s", s, err, socketKey)
		}
		c, err := NewClient(s)
		if c != nil || err == nil || !strings.Contains(err.Error(), socketKey) {
			t.Errorf("NewClient(%q) = %v, %v; want nil and an error naming %s", s, c, err, socketKey)
		}
	}
	dir := shortDir(t)
	valid := filepath.Join(dir, "d.sock") // no listener: the client must not dial
	if err := CheckSocket(valid); err != nil {
		t.Errorf("CheckSocket(%q) = %v", valid, err)
	}
	c, err := NewClient(valid)
	if err != nil {
		t.Fatalf("NewClient(%q): %v", valid, err)
	}
	if err := c.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}

	git, err := exec.LookPath("git")
	if err != nil {
		skipUnlessRequired(t, "steps 2 to 4 need git: %v", err)
	}
	root := repoRoot(t)
	show := exec.Command(git, "show", baseCommit+":internal/providers/docker/client.go")
	show.Dir = root
	base, err := show.Output()
	if err != nil {
		skipUnlessRequired(t, "steps 2 to 4 need the base commit %s: %v", baseCommit, err)
	}

	// Step 2: the base bodies print byte-equal to the moved ones. The one
	// difference the move makes is the exported name: newClient's body
	// called checkSocket, NewClient's calls CheckSocket, so that identifier
	// is renamed in the base before printing. Nothing else is normalised.
	bset := token.NewFileSet()
	bf, err := parser.ParseFile(bset, "base/client.go", base, 0)
	if err != nil {
		t.Fatal(err)
	}
	nset := token.NewFileSet()
	nf, err := parser.ParseFile(nset, "dockerengine.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(funcDecl(t, bf, "newClient").Body, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == "checkSocket" {
			id.Name = "CheckSocket"
		}
		return true
	})
	for _, p := range [][2]string{{"checkSocket", "CheckSocket"}, {"newClient", "NewClient"}} {
		was := printNode(t, bset, funcDecl(t, bf, p[0]).Body)
		now := printNode(t, nset, funcDecl(t, nf, p[1]).Body)
		if was != now {
			t.Errorf("%s's body differs from the base %s's:\n--- base\n%s\n--- moved\n%s", p[1], p[0], was, now)
		}
	}
	if !strings.Contains(string(base), `const socketKey = "providers.docker.socket"`) ||
		socketKey != "providers.docker.socket" {
		t.Errorf("socketKey = %q; want the base's providers.docker.socket", socketKey)
	}

	// Step 3: the docker provider's functions keep their signatures and
	// are one return of the shared construction.
	dset := token.NewFileSet()
	df, err := parser.ParseFile(dset, filepath.Join(root, "internal", "providers", "docker", "client.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range [][2]string{{"checkSocket", "dockerengine.CheckSocket(socket)"},
		{"newClient", "dockerengine.NewClient(socket)"}} {
		fd := funcDecl(t, df, p[0])
		if got, want := printNode(t, dset, fd.Type), printNode(t, bset, funcDecl(t, bf, p[0]).Type); got != want {
			t.Errorf("docker %s signature %q; want the base %q", p[0], got, want)
		}
		var ret *ast.ReturnStmt
		if len(fd.Body.List) == 1 {
			ret, _ = fd.Body.List[0].(*ast.ReturnStmt)
		}
		if ret == nil || len(ret.Results) != 1 || printNode(t, dset, ret.Results[0]) != p[1] {
			t.Errorf("docker %s body is not exactly `return %s`:\n%s", p[0], p[1], printNode(t, dset, fd.Body))
		}
	}

	// Step 4: no docker provider test is edited, and there is one checkSocket.
	diff := exec.Command(git, "diff", "--exit-code", baseCommit, "--", "internal/providers/docker/*_test.go")
	diff.Dir = root
	if out, err := diff.CombinedOutput(); err != nil || len(out) != 0 {
		t.Errorf("git diff of the docker provider's tests against %s: %v\n%s", baseCommit, err, out)
	}
	decl := regexp.MustCompile(`(?m)^func checkSocket\(`)
	var where []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == ".git" || n == "planning" || n == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for range decl.FindAllIndex(b, -1) {
			where = append(where, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(where) != 1 || !strings.HasSuffix(where[0], filepath.Join("providers", "docker", "client.go")) {
		t.Errorf("func checkSocket is declared in %v; want once, in internal/providers/docker/client.go", where)
	}
}

// shortDir is a directory for Unix sockets: t.TempDir under /var/folders
// exceeds macOS's 104-byte sun_path.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "de")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// listen serves h on a Unix socket under dir and returns its path and
// listener. The listener leaves its file behind when closed, so a closed
// one is "refused", not "absent".
func listen(t *testing.T, dir, name string, h http.Handler) (string, *net.UnixListener) {
	t.Helper()
	path := filepath.Join(dir, name)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	if h != nil {
		srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
		go func() { _ = srv.Serve(ln) }()
		t.Cleanup(func() { _ = srv.Close() })
	}
	t.Cleanup(func() { _ = ln.Close() })
	return path, ln
}

// unixClient is a plain http.Client whose transport dials path, as moby's
// does.
func unixClient(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}}}
}

func send(t *testing.T, c *http.Client, ctx context.Context, method, path string, body io.Reader) error {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, "http://example.com"+path, body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
}

func ok(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_ping" {
		w.Header().Set("Api-Version", "1.53")
	}
	_, _ = io.WriteString(w, "OK")
}

// failingConn fails every Write once failing is set, as a connection whose
// peer has gone does (EPIPE).
type failingConn struct {
	net.Conn
	failing *atomic.Bool
}

func (c failingConn) Write(b []byte) (int, error) {
	if c.failing.Load() {
		return 0, &net.OpError{Op: "write", Net: "unix", Err: os.NewSyscallError("write", syscall.EPIPE)}
	}
	return c.Conn.Write(b)
}

// reuseRig is the failed-write-on-reuse row: the first dial connects and
// later ones are refused; once broken, every write on the first connection
// fails.
type reuseRig struct {
	client  *http.Client
	dials   atomic.Int32
	failing atomic.Bool
}

func newReuseRig(t *testing.T) *reuseRig {
	t.Helper()
	path, _ := listen(t, shortDir(t), "s", http.HandlerFunc(ok))
	r := &reuseRig{}
	r.client = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		if r.dials.Add(1) > 1 {
			return nil, &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
		}
		var d net.Dialer
		c, err := d.DialContext(ctx, "unix", path)
		if err != nil {
			return nil, err
		}
		return failingConn{Conn: c, failing: &r.failing}, nil
	}}}
	// moby's version negotiation, untracked: it leaves the connection idle
	// in the pool.
	if err := send(t, r.client, context.Background(), http.MethodGet, "/_ping", nil); err != nil {
		t.Fatalf("GET /_ping: %v", err)
	}
	r.failing.Store(true)
	return r
}

// gotConnTracker is the semantics F24 removed: GetConn clears, GotConn sets.
func gotConnTracker(ctx context.Context) (context.Context, *atomic.Bool) {
	var b atomic.Bool
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { b.Store(false) },
		GotConn: func(httptrace.GotConnInfo) { b.Store(true) },
	}), &b
}

// nginx-docker-runtime TC-105: Track reports whether the request was fully written to the Engine
// Owner WI 2.1. Type: integration. Requirements: FR-4, NFR-4 (F6, A-39; reviews F24, F31).
func TestTrackDelivery(t *testing.T) {
	dir := shortDir(t)
	refused, rl := listen(t, dir, "refused", nil)
	if err := rl.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(refused); err != nil {
		t.Fatalf("the refused socket's file must remain: %v", err)
	}
	absent := filepath.Join(dir, "absent")
	answered, _ := listen(t, dir, "answered", http.HandlerFunc(ok))
	dropped, _ := listen(t, dir, "dropped", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the full request is read
		c, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = c.Close()
		}
	}))

	// Step 1.
	for _, row := range []struct {
		name, path string
		wantErr    bool
		want       bool
	}{
		{"refused", refused, true, false},
		{"absent", absent, true, false},
		{"answered", answered, false, true},
		{"dropped", dropped, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, d := Track(context.Background())
			err := send(t, unixClient(row.path), ctx, http.MethodPost, "/containers/x/restart", nil)
			if (err != nil) != row.wantErr {
				t.Fatalf("request error %v; want an error %v", err, row.wantErr)
			}
			if row.name == "dropped" && !errors.Is(err, io.EOF) {
				t.Errorf("dropped: %v; want an EOF-class transport error", err)
			}
			if got := d.Connected(); got != row.want {
				t.Errorf("Connected() = %v; want %v (%v)", got, row.want, err)
			}
		})
	}

	// Step 2: GetConn clears what the first request set.
	t.Run("reset by GetConn", func(t *testing.T) {
		var ln *net.UnixListener
		var once sync.Once
		path, l := listen(t, shortDir(t), "s", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Connection", "close")
			ok(w, r)
			once.Do(func() { go func() { _ = ln.Close() }() })
		}))
		ln = l
		c := unixClient(path)
		ctx, d := Track(context.Background())
		if err := send(t, c, ctx, http.MethodGet, "/_ping", nil); err != nil {
			t.Fatalf("first request: %v", err)
		}
		if !d.Connected() {
			t.Error("Connected() false after the answered first request")
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			conn, err := net.Dial("unix", path)
			if err != nil {
				break
			}
			_ = conn.Close()
			if time.Now().After(deadline) {
				t.Fatal("the listener did not close")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := send(t, c, ctx, http.MethodPost, "/containers/x/kill", nil); err == nil {
			t.Fatal("second request succeeded with the listener closed")
		}
		if d.Connected() {
			t.Error("Connected() true after the refused second request: the first leaked into it")
		}
	})

	// Steps 3 and 4: a bodyless POST on a reused connection whose writes fail.
	t.Run("failed write on reuse", func(t *testing.T) {
		r := newReuseRig(t)
		ctx, d := Track(context.Background())
		err := send(t, r.client, ctx, http.MethodPost, "/containers/x/kill", nil)
		if err == nil {
			t.Fatal("the POST succeeded on a broken connection")
		}
		if d.Connected() {
			t.Errorf("Connected() true for a request that was never written (%v)", err)
		}
		if got := r.dials.Load(); got != 2 {
			t.Errorf("dials = %d; want 2: the first connection and net/http's one refused retry", got)
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			t.Errorf("error %v; want the refused redial to end it", err)
		}
		// Negative control (step 4). The retry's GetConn clears the
		// GotConn tracker too, so for this row both semantics agree.
		r2 := newReuseRig(t)
		gctx, g := gotConnTracker(context.Background())
		_ = send(t, r2.client, gctx, http.MethodPost, "/containers/x/kill", nil)
		if g.Load() {
			t.Error("the GotConn tracker reported true; net/http's nothingWritten retry should have cleared it")
		}
	})

	// The row that tells the two semantics apart: a request that cannot be
	// retried (an unrewindable body larger than the transport's 4 KiB write
	// buffer), whose write fails on the reused connection. WroteRequest
	// carries the write error; GotConn has already fired.
	t.Run("failed unretried write on reuse", func(t *testing.T) {
		body := func() io.Reader { return io.NopCloser(strings.NewReader(strings.Repeat("x", 8192))) }
		r := newReuseRig(t)
		ctx, d := Track(context.Background())
		if err := send(t, r.client, ctx, http.MethodPost, "/containers/x/exec", body()); err == nil {
			t.Fatal("the POST succeeded on a broken connection")
		}
		if d.Connected() {
			t.Error("Connected() true for a request whose write failed")
		}
		if got := r.dials.Load(); got != 1 {
			t.Errorf("dials = %d; want 1: an unrewindable body is not retried", got)
		}
		r2 := newReuseRig(t)
		gctx, g := gotConnTracker(context.Background())
		_ = send(t, r2.client, gctx, http.MethodPost, "/containers/x/exec", body())
		if !g.Load() {
			t.Error("the GotConn tracker reported false: this row no longer tells the semantics apart")
		}
	})

	// Step 5: the same through a real moby client.
	t.Run("moby client", func(t *testing.T) {
		for _, row := range []struct {
			name, path string
			want       bool
		}{{"answered", answered, true}, {"refused", refused, false}} {
			c, err := NewClient(row.path)
			if err != nil {
				t.Fatal(err)
			}
			ctx, d := Track(context.Background())
			_, err = c.Ping(ctx, client.PingOptions{})
			if (err == nil) != row.want || d.Connected() != row.want {
				t.Errorf("%s: Ping %v, Connected() %v; want success and Connected() %v", row.name, err,
					d.Connected(), row.want)
			}
			_ = c.Close()
		}
	})

	// A Delivery read from several goroutines while its request runs.
	t.Run("race", func(t *testing.T) {
		ctx, d := Track(context.Background())
		var wg sync.WaitGroup
		stop := make(chan struct{})
		for range 4 {
			wg.Go(func() {
				for {
					select {
					case <-stop:
						return
					default:
						_ = d.Connected()
					}
				}
			})
		}
		for range 3 {
			_ = send(t, unixClient(answered), ctx, http.MethodGet, "/_ping", nil)
		}
		close(stop)
		wg.Wait()
		if !d.Connected() {
			t.Error("Connected() false after answered requests")
		}
	})

	// Step 7 (assigned to WI 2.2): Track's doc comment states when
	// WroteRequest fires, and why false still means "not delivered".
	t.Run("doc comment", func(t *testing.T) {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "dockerengine.go", nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		doc := strings.Join(strings.Fields(funcDecl(t, f, "Track").Doc.Text()), " ")
		for _, want := range []string{
			"WroteRequest fires once the request is written into the transport's buffer, before that buffer is flushed",
			"go1.26.11 net/http",
			"nothingWrittenError",
			"no body or a rewindable one, as every moby request has",
			"the retry's GetConn clears the flag, so a failed redial reports false",
			"whose failed flush was not retried, report true",
			"the safe direction",
		} {
			if !strings.Contains(doc, want) {
				t.Errorf("Track's doc comment does not say %q:\n%s", want, doc)
			}
		}
	})
}

// nginx-docker-runtime TC-106: dockerengine is a leaf, and the nginx package reaches the Engine
// only through it
// Owner WI 2.1. Type: unit. Requirements: CON-3, CON-2, CON-7 (D-11, F1).
func TestDockerEngineIsALeaf(t *testing.T) {
	root := repoRoot(t)
	list := exec.Command("go", "list", "-json", "./internal/dockerengine")
	list.Dir = root
	out, err := list.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	var p struct {
		ImportPath  string
		Imports     []string
		GoFiles     []string
		TestGoFiles []string
	}
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Imports) == 0 {
		t.Fatal("go list reported no imports for internal/dockerengine")
	}
	for _, imp := range p.Imports {
		first, _, _ := strings.Cut(imp, "/")
		moby := strings.HasPrefix(imp, "github.com/moby/moby/client") || strings.HasPrefix(imp, "github.com/moby/moby/api")
		if !moby && strings.Contains(first, ".") {
			t.Errorf("internal/dockerengine imports %s: only the moby client and api and the standard library", imp)
		}
		if strings.Contains(imp, "/internal/") && !moby {
			t.Errorf("internal/dockerengine imports the module's own %s: it must be a leaf", imp)
		}
	}

	deps := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", "./internal/providers/nginx")
	deps.Dir = root
	d, err := deps.Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	if !strings.Contains("\n"+string(d), "\ngithub.com/mauktik/nexus/internal/dockerengine\n") {
		t.Error("internal/providers/nginx does not depend on internal/dockerengine")
	}
	all := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", "./internal/providers/nginx/...")
	all.Dir = root
	a, err := all.Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	for dep := range strings.Lines(string(a)) {
		dep = strings.TrimSpace(dep)
		if dep == "github.com/mauktik/nexus/internal/providers/docker" ||
			strings.HasPrefix(dep, "github.com/mauktik/nexus/internal/providers/docker/") {
			t.Errorf("an nginx package depends on %s: no provider-to-provider dependency", dep)
		}
	}

	files := append(append([]string{}, p.GoFiles...), p.TestGoFiles...)
	if len(files) < 2 {
		t.Fatalf("files %v", files)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(b, []byte("// SPDX-FileCopyrightText: 2026 Mauktik Gandhi\n// SPDX-License-Identifier: Apache-2.0\n")) {
			t.Errorf("%s does not start with the SPDX header", f)
		}
	}
}
