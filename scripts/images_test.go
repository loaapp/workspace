package scripts

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Nothing here builds an image: the text of what stamps one is held, so that a Dockerfile that loses
// its arguments or its call to ldflags.sh, or a release workflow that goes back to its own flags,
// fails a test and not a node that refuses the daemon it was given.

func read(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(here(t), "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBothDockerfilesStampTheDaemonThroughLdflagsSh(t *testing.T) {
	for _, file := range []string{"deploy/agentcore/Dockerfile", "deploy/docker/Dockerfile"} {
		text := read(t, file)
		for _, want := range []string{
			"ARG WORKSPACE_VERSION", "ARG WORKSPACE_COMMIT", "ARG WORKSPACE_DATE",
			`test -n "$WORKSPACE_VERSION" -a -n "$WORKSPACE_COMMIT" -a -n "$WORKSPACE_DATE"`,
			`scripts/ldflags.sh "$WORKSPACE_VERSION" "$WORKSPACE_COMMIT" "$WORKSPACE_DATE"`,
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s no longer holds %q", file, want)
			}
		}
		// the one go build of the daemon is the stamped one
		builds := regexp.MustCompile(`go build[^\n]*./cmd/workspace`).FindAllString(text, -1)
		if len(builds) != 1 || !strings.Contains(builds[0], "-ldflags") {
			t.Errorf("%s builds the daemon %d times, and not through -ldflags: %q", file, len(builds), builds)
		}
		if strings.Contains(text, "-X main.version") {
			t.Errorf("%s writes the flags itself: they are scripts/ldflags.sh's", file)
		}
	}
}

func TestTheBuildScriptsPassTheStampToTheirDockerfiles(t *testing.T) {
	for _, file := range []string{"deploy/agentcore/build.sh", "deploy/docker/build.sh"} {
		text := read(t, file)
		for _, want := range []string{"scripts/stamp.sh", "WORKSPACE_VERSION=$version", "WORKSPACE_COMMIT=$commit", "WORKSPACE_DATE=$date", "--release"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s no longer holds %q", file, want)
			}
		}
	}
}

func TestTheReleaseWorkflowTakesItsFlagsFromLdflagsSh(t *testing.T) {
	text := read(t, ".github/workflows/release.yml")
	calls := strings.Count(text, `scripts/ldflags.sh "${RELEASE_VERSION}" "${commit}" "${date}"`)
	if calls != 2 {
		t.Errorf("the workflow calls scripts/ldflags.sh %d times with the release version, the commit and the date; it builds linux and darwin, so twice", calls)
	}
	if strings.Contains(text, "-X main.version") {
		t.Error("the workflow writes the flags itself: they are scripts/ldflags.sh's")
	}
}
