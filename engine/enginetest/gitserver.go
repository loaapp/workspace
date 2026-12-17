package enginetest

import (
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/loaapp/workspace/internal/testenv"
)

// MadeUpCredential is the credential the tests' git servers ask for. It is
// made up: it opens nothing anywhere but a test's own server.
const (
	MadeUpUser       = "x-access-token"
	MadeUpToken      = "made-up-token-for-tests-0451"
	MadeUpCredential = MadeUpUser + ":" + MadeUpToken
)

// GitRequest is one request a GitServer was sent.
type GitRequest struct {
	Path          string
	Authorization string // the header as it was sent, "" when there was none
	Allowed       bool   // whether the server went on to answer it
}

// GitServerOptions say how a GitServer behaves.
type GitServerOptions struct {
	// Credential is the user:token every request must carry; "" serves
	// anyone.
	Credential string
	// RedirectTo, when set, is another server's base URL: every request is
	// answered with a redirect there and nothing else.
	RedirectTo string
	// Hold, when set, is called with each request the server is about to
	// answer, before it answers: a test may keep a git waiting here.
	Hold func(GitRequest)
}

// GitServer is a bare repository served over HTTP on the test's own
// machine by git's own backend, which keeps what it was sent.
type GitServer struct {
	// URL is the repository's; Base is the server's, with no path.
	URL, Base string

	mu   sync.Mutex
	seen []GitRequest
}

// ServeGit serves the bare repository at bare. A test that needs git's
// HTTP backend skips where git has none.
func ServeGit(t testing.TB, bare string, o GitServerOptions) *GitServer {
	t.Helper()
	out, err := exec.Command(GitBin(t), "--exec-path").Output()
	if err != nil {
		t.Fatalf("asking git where its programs are: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		testenv.Skip(t, "git has no HTTP backend here (%s)", backend)
	}
	Git(t, bare, "config", "http.receivepack", "true")
	serve := &cgi.Handler{Path: backend, Env: []string{
		"GIT_PROJECT_ROOT=" + filepath.Dir(bare), "GIT_HTTP_EXPORT_ALL=1",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "HOME=" + filepath.Dir(bare),
	}}
	s := &GitServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := GitRequest{Path: r.URL.Path, Authorization: r.Header.Get("Authorization")}
		user, pass, _ := r.BasicAuth()
		req.Allowed = o.RedirectTo == "" && (o.Credential == "" || user+":"+pass == o.Credential)
		s.mu.Lock()
		s.seen = append(s.seen, req)
		s.mu.Unlock()
		switch {
		case o.RedirectTo != "":
			http.Redirect(w, r, o.RedirectTo+r.URL.RequestURI(), http.StatusFound)
		case !req.Allowed:
			w.Header().Set("WWW-Authenticate", `Basic realm="a test's repository"`)
			http.Error(w, "a credential is needed", http.StatusUnauthorized)
		default:
			if o.Hold != nil {
				o.Hold(req)
			}
			serve.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	s.Base = srv.URL
	s.URL = srv.URL + "/" + filepath.Base(bare)
	return s
}

// Sent is every request the server was sent, in order.
func (s *GitServer) Sent() []GitRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]GitRequest(nil), s.seen...)
}

// Credentialed is how many requests carried a credential of any kind.
func (s *GitServer) Credentialed() int {
	n := 0
	for _, r := range s.Sent() {
		if r.Authorization != "" {
			n++
		}
	}
	return n
}
