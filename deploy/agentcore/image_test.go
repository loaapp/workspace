//go:build agentcore_image

// Package agentcore holds the test of the image in this directory. It is not
// part of `go test ./...`: it builds an image and runs containers, so it is
// selected by a build tag, and `deploy/agentcore/build.sh --test` runs it. The
// lean image is built from the checkout and started with its own start.sh as
// AgentCore starts a container (root, CAP_SYS_ADMIN, no seccomp filter); its
// daemon must prove its confinement, answer GET /ping and hold none of the
// cloud credentials the runtime injects. Nothing calls AWS.
package agentcore

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// the bounds of a build and a start: hang guards, not waits the test relies on
const (
	buildGuard = 20 * time.Minute
	startGuard = 3 * time.Minute
	callGuard  = 30 * time.Second
)

const token = "wst_image_test_token"

// the cloud credentials a runtime injects, made up: none may reach the
// daemon's environment or a command's. The names are the AWS SDKs' own
// (the credential provider chain's environment and container sources).
var cloudEnv = []string{
	"AWS_ACCESS_KEY_ID=AKIATESTTESTTESTTEST",
	"AWS_SECRET_ACCESS_KEY=secret-test-value-0001",
	"AWS_SESSION_TOKEN=session-test-value-0002",
	"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI=/v2/credentials/test-0003",
	"AWS_CONTAINER_CREDENTIALS_FULL_URI=http://169.254.170.2/test-0004",
	"AWS_CONTAINER_AUTHORIZATION_TOKEN=container-token-test-0005",
	"AWS_WEB_IDENTITY_TOKEN_FILE=/tmp/test-0006",
	"AWS_ROLE_ARN=arn:aws:iam::000000000000:role/test-0007",
	"AWS_REGION=us-east-1",
}

func docker(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "docker", args...)
}

func TestTheLeanImageStartsAndTheDaemonHoldsItsConfinement(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatalf("this test was asked for and docker is not on the PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), callGuard)
	arch, err := docker(ctx, "info", "--format", "{{.Architecture}}").Output()
	cancel()
	if err != nil {
		t.Fatalf("the Docker engine does not answer: %v", err)
	}
	if a := strings.TrimSpace(string(arch)); a != "aarch64" && a != "arm64" {
		ctx, cancel := context.WithTimeout(context.Background(), callGuard)
		ls, _ := docker(ctx, "buildx", "ls").Output()
		cancel()
		if !strings.Contains(string(ls), "linux/arm64") {
			t.Fatalf("the Docker engine is %s and has no linux/arm64 emulation", a)
		}
	}
	_, here, _, _ := runtime.Caller(0)
	dir := filepath.Dir(here)

	prefix := fmt.Sprintf("workspace-agentcore-test-%d", os.Getpid())
	tag := prefix + ":lean"
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = docker(ctx, "image", "rm", "-f", tag).Run()
	})

	// the script's own build, its tag overridden by the test's
	buildCtx, cancelBuild := context.WithTimeout(context.Background(), buildGuard)
	defer cancelBuild()
	build := exec.CommandContext(buildCtx, "bash", filepath.Join(dir, "build.sh"), "--toolchain", "none")
	build.Env = append(os.Environ(), "WORKSPACE_AGENTCORE_TAG="+tag)
	out, err := build.CombinedOutput()
	if err != nil {
		t.Fatalf("build.sh: %v\n%s", err, tail(out))
	}
	if !strings.Contains(string(out), "size:") {
		t.Errorf("build.sh printed no size:\n%s", tail(out))
	}

	// the daemon in the image says the version the checkout is (scripts/stamp.sh, which
	// build.sh stamped it from): the tag, from a clean tree at exactly a tag, else dryrun-<commit>.
	// Never "dev", which a node that requires the Workspace version it links cannot tell from a
	// build nobody stamped.
	wantVersion := stampedVersion(t, filepath.Join(dir, "..", ".."))
	vctx, vcancel := context.WithTimeout(context.Background(), callGuard)
	said, err := docker(vctx, "run", "--rm", "--entrypoint", "/usr/local/bin/workspace", tag, "--version").CombinedOutput()
	vcancel()
	if err != nil || !strings.Contains(string(said), wantVersion) || strings.Contains(string(said), "version dev ") {
		t.Fatalf("workspace --version in the image said %q (%v), and this checkout is %s", said, err, wantVersion)
	}

	sum := sha256.Sum256([]byte(token))
	hash := hex.EncodeToString(sum[:])
	// AgentCore's container: root, CAP_SYS_ADMIN, no seccomp filter, no
	// AppArmor profile. (Docker's /proc/sys is not a mount of its own, so
	// start.sh's remount of it, which AgentCore's read-only one needs, finds
	// nothing to remount here and says so.)
	flags := []string{"--cap-add", "SYS_ADMIN", "--security-opt", "seccomp=unconfined",
		"--security-opt", "apparmor=unconfined", "--security-opt", "systempaths=unconfined",
		"-e", "WORKSPACE_TOKEN_HASH=" + hash}
	for _, e := range cloudEnv {
		flags = append(flags, "-e", e)
	}

	// start.sh as it is, over a repository made locally (no network, no
	// secret): the daemon's start-up proof runs and the daemon serves.
	t.Run("local workspace: the daemon proves its confinement and holds no credential", func(t *testing.T) {
		c := run(t, prefix+"-local", tag, append(flags, "-e", "WORKSPACE_SETUP=local"), "the confinement holds", "serving")
		c.pings(t)
		c.engineVersion(t, wantVersion)
		c.holdsNoCredential(t, true)
		if st := c.exec(t, "cat", "/proc/1/status"); !strings.Contains(st, "NoNewPrivs:\t1") {
			t.Errorf("the daemon may gain privileges:\n%s", st)
		}
		if st := c.exec(t, "cat", "/proc/1/status"); !strings.Contains(st, "Uid:\t1000\t1000") {
			t.Errorf("the daemon does not run as uid 1000:\n%s", st)
		}
	})

	// the way AgentCore places a workspace: the root is empty and the first
	// call places it. The proof comes with the placement.
	t.Run("first call: the daemon serves, unplaced, with no credential", func(t *testing.T) {
		c := run(t, prefix+"-first", tag, append(flags, "-e", "WORKSPACE_SETUP=first_call"), "serving")
		c.pings(t)
		c.engineVersion(t, wantVersion)
		c.holdsNoCredential(t, false)
	})

	// a step that fails stops the entrypoint, saying which
	t.Run("no hash: the entrypoint stops", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), startGuard)
		defer cancel()
		out, err := docker(ctx, "run", "--rm", "--name", prefix+"-nohash", "-e", "WORKSPACE_SETUP=local", tag).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "WORKSPACE_TOKEN_HASH is not set") {
			t.Errorf("start.sh went on without a hash (err %v):\n%s", err, tail(out))
		}
	})
}

// container is a running container of the image with its port published.
type container struct {
	name, addr string
}

// run starts the image with its own entrypoint and the flags, waits for every
// line of want to appear in its output, and removes the container at the end.
func run(t *testing.T, name, tag string, flags []string, want ...string) *container {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), startGuard)
	args := append([]string{"run", "--rm", "--name", name, "-p", "127.0.0.1::8000"}, flags...)
	cmd := docker(ctx, append(args, tag)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		rm, stop := context.WithTimeout(context.Background(), time.Minute)
		defer stop()
		_ = docker(rm, "rm", "-f", name).Run()
		cancel()
		_ = cmd.Wait()
	})

	var log strings.Builder
	seen := map[string]bool{}
	sc := bufio.NewScanner(io.TeeReader(stdout, &log))
	for len(seen) < len(want) && sc.Scan() {
		for _, w := range want {
			if strings.Contains(sc.Text(), w) {
				seen[w] = true
			}
		}
	}
	for _, w := range want {
		if !seen[w] {
			t.Fatalf("the output never said %q:\n%s", w, tail([]byte(log.String())))
		}
	}
	if strings.Contains(log.String(), "does not hold") {
		t.Errorf("the log says the confinement does not hold:\n%s", tail([]byte(log.String())))
	}
	pctx, pcancel := context.WithTimeout(context.Background(), callGuard)
	defer pcancel()
	port, err := docker(pctx, "port", name, "8000/tcp").Output()
	if err != nil {
		t.Fatalf("docker port: %v", err)
	}
	return &container{name: name, addr: strings.TrimSpace(strings.SplitN(string(port), "\n", 2)[0])}
}

// exec runs a command in the container as root and returns what it printed.
func (c *container) exec(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), callGuard)
	defer cancel()
	out, err := docker(ctx, append([]string{"exec", c.name}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker exec %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// pings asks GET /ping, which takes no token.
func (c *container) pings(t *testing.T) {
	t.Helper()
	res, err := (&http.Client{Timeout: callGuard}).Get("http://" + c.addr + "/ping")
	if err != nil {
		t.Fatalf("GET /ping: %v", err)
	}
	defer res.Body.Close()
	var body struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("GET /ping: status %d, %v", res.StatusCode, err)
	}
	if body.Status != "Healthy" && body.Status != "HealthyBusy" {
		t.Errorf("GET /ping said %q", body.Status)
	}
}

// engineVersion reads GET /control/status, whose engine_version is what a node compares with
// the Workspace version it links, and holds it to want, the version `--version` said.
func (c *container) engineVersion(t *testing.T, want string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://"+c.addr+"/control/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Workspace-Token", token)
	res, err := (&http.Client{Timeout: callGuard}).Do(req)
	if err != nil {
		t.Fatalf("GET /control/status: %v", err)
	}
	defer res.Body.Close()
	var body struct {
		EngineVersion string `json:"engine_version"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("GET /control/status: status %d, %v", res.StatusCode, err)
	}
	if body.EngineVersion != want {
		t.Errorf("the status says engine_version %q, and `--version` says %q", body.EngineVersion, want)
	}
}

// stampedVersion is what scripts/stamp.sh says the checkout at root is.
func stampedVersion(t *testing.T, root string) string {
	t.Helper()
	out, err := exec.Command("bash", filepath.Join(root, "scripts", "stamp.sh")).Output()
	if err != nil {
		t.Fatalf("scripts/stamp.sh: %v", err)
	}
	f := strings.Fields(string(out))
	if len(f) != 3 {
		t.Fatalf("scripts/stamp.sh printed %q", out)
	}
	return f[0]
}

// holdsNoCredential checks the daemon's own environment, which its uid can
// read, and, where the workspace is placed, what a confined command sees.
func (c *container) holdsNoCredential(t *testing.T, placed bool) {
	t.Helper()
	environ := strings.ReplaceAll(c.exec(t, "cat", "/proc/1/environ"), "\x00", "\n")
	if environ == "" {
		t.Fatal("the daemon's environment is empty to read: is it process 1?")
	}
	for _, e := range cloudEnv {
		name, value, _ := strings.Cut(e, "=")
		if strings.Contains(environ, name+"=") || strings.Contains(environ, value) {
			t.Errorf("the daemon's environment holds %s", name)
		}
	}
	if strings.Contains(environ, "AWS_") {
		t.Errorf("the daemon's environment holds an AWS_ variable:\n%s", environ)
	}
	// the tools exist only once the workspace is placed
	ctx, cancel := context.WithTimeout(context.Background(), callGuard)
	defer cancel()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "image-test", Version: "0"}, nil).Connect(ctx,
		&sdk.StreamableClientTransport{Endpoint: "http://" + c.addr, HTTPClient: &http.Client{Transport: header{token}}}, nil)
	if err != nil {
		if placed {
			t.Fatalf("the workspace is placed and the daemon does not take a call: %v", err)
		}
		return // not placed: nothing a command could see yet
	}
	defer session.Close()
	res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "shell", Arguments: map[string]any{"command": "env"}})
	if err != nil || res.IsError {
		t.Fatalf("shell env: %v %+v", err, res)
	}
	var seen strings.Builder
	for _, part := range res.Content {
		if tc, ok := part.(*sdk.TextContent); ok {
			seen.WriteString(tc.Text)
		}
	}
	if seen.Len() == 0 {
		t.Fatal("a command printed no environment")
	}
	for _, e := range cloudEnv {
		name, value, _ := strings.Cut(e, "=")
		if strings.Contains(seen.String(), name+"=") || strings.Contains(seen.String(), value) {
			t.Errorf("a confined command sees %s", name)
		}
	}
}

// header sends the token in the header AgentCore's allowlist carries it in.
type header struct{ token string }

func (h header) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Workspace-Token", h.token)
	return http.DefaultTransport.RoundTrip(r)
}

// tail is the last lines of a log, for a failure to show.
func tail(b []byte) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	return strings.Join(lines, "\n")
}
