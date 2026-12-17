package daemon_test

import (
	"fmt"
	"os/exec"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/internal/testenv"
)

// One command starts a server and another reaches it at 127.0.0.1, as on
// any machine, under the machine's confinement: by the address as it is,
// with the proxy the environment sets and round it. Under bubblewrap each
// command has a network of its own, and the confinement's helper puts the
// other commands' servers on its loopback (docs/decisions/loopback.md);
// under Seatbelt loopback is shared. The daemon's first real use found
// that a second command could reach a server only through the proxy, with
// nothing saying so, and four models of four tried the plain way first
// (docs/notes/first-sessions-report.md).
func TestOneCommandReachesAnothersServer(t *testing.T) {
	for _, program := range []string{"python3", "curl"} {
		if _, err := exec.LookPath(program); err != nil {
			testenv.Skip(t, "%s is not on this machine's PATH: the test serves with python3 and fetches with curl", program)
		}
	}
	g := newGitPlace(t, "made-up", nil)
	session, stop := g.connect(t)

	listed, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	for _, def := range listed.Tools {
		assert.LessOrEqual(t, len(def.Description), 1500, "%s: a description is at most 1,500 characters", def.Name)
		if def.Name == "shell" {
			assert.Contains(t, def.Description, "at 127.0.0.1 on its port")
			assert.NotContains(t, def.Description, "--noproxy", "there is no way round to warn of")
		}
	}

	started, refused := called(t, session, "shell", map[string]any{"command": "exec python3 -u -m http.server 0 --bind 127.0.0.1", "background": true})
	require.False(t, refused, started)
	id := regexp.MustCompile(`process: (p\d+)`).FindStringSubmatch(started)
	require.Len(t, id, 2, started)
	assert.Contains(t, started, `until\": \"listening`, "a background start says how to wait for a server")
	listening, refused := called(t, session, "process_wait", map[string]any{"process": id[1], "until": "listening"})
	require.False(t, refused, listening)
	port := regexp.MustCompile(`"port":(\d+)`).FindStringSubmatch(listening)
	require.Len(t, port, 2, listening)

	// once the wait has answered, the next command reaches the server with
	// its first instruction: through the proxy, round it, and by name
	for how, fetch := range map[string]string{
		"the address as it is": "curl -s -o /dev/null -w 'status=%%{http_code}' http://127.0.0.1:%s/",
		"round the proxy":      "curl -s --noproxy '*' -o /dev/null -w 'status=%%{http_code}' http://127.0.0.1:%s/",
		"localhost, with none": "curl -s --noproxy '*' -o /dev/null -w 'status=%%{http_code}' http://localhost:%s/",
		"a program of its own": `python3 -c "import urllib.request; print('status=%%d' %% urllib.request.build_opener(urllib.request.ProxyHandler({})).open('http://127.0.0.1:%s/', timeout=5).status)"`,
	} {
		out, refused := called(t, session, "shell", map[string]any{"command": fmt.Sprintf(fetch, port[1])})
		require.False(t, refused, out)
		assert.Contains(t, out, "status=200", how)
		assert.NotContains(t, out, "network of its own", how)
	}

	// and when the server has ended, it is refused
	_, _ = called(t, session, "process_kill", map[string]any{"process": id[1]})
	gone, refused := called(t, session, "shell", map[string]any{"command": fmt.Sprintf("curl -s --noproxy '*' -m 5 -o /dev/null http://127.0.0.1:%s/; echo exit=$?", port[1])})
	require.False(t, refused, gone)
	assert.NotContains(t, gone, "exit=0", "a server that has ended is not there")
	require.NoError(t, stop())
}

// What a command reached outside the machine, and what it was refused, is
// in the daemon's record: the host, the port, and whether it was allowed.
// Nothing a request carried is: not its path, its query, a header or its
// body. Before this the proxy kept no record at all, and an owner could
// not see which hosts a project wanted.
func TestTheRecordSaysWhichHostsACommandAskedFor(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		testenv.Skip(t, "curl is not on this machine's PATH: the test's command fetches with it")
	}
	g := newGitPlace(t, "made-up", nil)
	session, stop := g.connect(t)
	out, refused := called(t, session, "shell", map[string]any{"command": `curl -s -m 10 -o /dev/null -w 'plain=%{http_code}\n' -H 'Authorization: Bearer header-secret' -d 'body-secret' 'http://not-allowed.invalid/private/path?token=query-secret'
curl -s -m 10 -o /dev/null -w 'tunnel=%{http_code}\n' 'https://also-not-allowed.invalid/another/path'; true`})
	require.False(t, refused, out)
	assert.Contains(t, out, "plain=403")
	require.NoError(t, stop())
	log := g.log.String()
	assert.Contains(t, log, `msg=connection host=not-allowed.invalid port=80 allowed=false why="the host is not allowed"`)
	assert.Contains(t, log, `msg=connection host=also-not-allowed.invalid port=443 allowed=false`)
	assert.Contains(t, out, "refused also-not-allowed.invalid, not-allowed.invalid", "and the command's result said which hosts were refused")
	assert.Contains(t, log, `msg="hosts commands asked for and were refused, since the start" hosts="also-not-allowed.invalid:443 (1), not-allowed.invalid:80 (1)"`,
		"said once more when the daemon stops, where an owner reads it")
	for _, never := range []string{"private/path", "another/path", "query-secret", "header-secret", "body-secret", "Bearer"} {
		assert.NotContains(t, log, never, "the record holds nothing a request carried")
	}
}
