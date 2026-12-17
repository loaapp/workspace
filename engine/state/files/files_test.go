package files

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/state"
	"github.com/loaapp/workspace/engine/state/statetest"
)

var bg = context.Background()

func mustOpen(t *testing.T, dir string) *State {
	t.Helper()
	s, err := Open(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestContract(t *testing.T) {
	statetest.Run(t, func(t *testing.T) state.State { return mustOpen(t, filepath.Join(t.TempDir(), "state")) })
	statetest.RunRetention(t, func(t *testing.T, keep state.Retention) state.State {
		s, err := OpenKeeping(filepath.Join(t.TempDir(), "state"), keep)
		require.NoError(t, err)
		return s
	})
}

// What was written is there for the next engine: the processes, what they
// printed, and what was kept.
func TestTheStateIsFoundAgain(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := mustOpen(t, dir)
	p := statetest.Sample("p1")
	p.Call, p.Watches = "call-7", []state.Watch{{Name: "ready", Pattern: "ready", Matched: true, Line: "ready", Offset: 8}}
	_, _, err := s.CreateProcess(bg, p)
	require.NoError(t, err)
	require.NoError(t, s.AppendOutput(bg, "p1", []byte("booting\nready\n")))
	ref, err := s.PutBlob(bg, []byte("a long diff"))
	require.NoError(t, err)
	require.NoError(t, s.Close())

	again := mustOpen(t, dir)
	back, err := again.GetProcess(bg, "p1")
	require.NoError(t, err)
	assert.Equal(t, p, back)
	out, size, err := again.ReadOutput(bg, "p1", 0, 100)
	require.NoError(t, err)
	assert.Equal(t, "booting\nready\n", string(out))
	assert.Equal(t, int64(14), size)
	blob, err := again.GetBlob(bg, ref)
	require.NoError(t, err)
	assert.Equal(t, "a long diff", string(blob))
	assert.Empty(t, again.Damaged())

	raw, err := os.ReadFile(filepath.Join(dir, "version"))
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("%d\n", state.Version), string(raw), "the directory says its version from its first write")
	info, _ := os.Stat(dir)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm(), "only its owner reads the state")
}

// One writer: a second open of the directory is refused plainly, while the
// first has it; and is taken when the first lets go.
func TestASecondOpenIsRefusedWhileTheFirstHasTheDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	first := mustOpen(t, dir)
	_, err := Open(dir)
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, state.CodeLocked), "%v", err)
	assert.False(t, fault.IsRetryable(err), "waiting does not help: another engine has it")
	assert.Contains(t, err.Error(), fmt.Sprintf("held by process %d", os.Getpid()), "the refusal says who holds it")

	require.NoError(t, first.Close())
	second, err := Open(dir)
	require.NoError(t, err, "let go of, it opens")
	require.NoError(t, second.Close())
}

// The lock is the operating system's, so it is another process's as much as
// this one's, and it goes when its holder goes however the holder dies:
// nothing is left to take over, and nothing is decided from a process id
// read out of a file.
func TestTheLockIsHeldAcrossProcessesAndGoesWithItsHolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	holder := exec.Command(os.Args[0], "-test.run=^TestHelperHoldsTheLock$")
	holder.Env = append(os.Environ(), "STATE_LOCK_HELPER_DIR="+dir)
	holder.Stderr = os.Stderr
	stdin, err := holder.StdinPipe()
	require.NoError(t, err)
	stdout, err := holder.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, holder.Start())
	t.Cleanup(func() { _ = holder.Process.Kill(); _ = stdin.Close() })
	lines := bufio.NewReader(stdout)
	for {
		line, err := lines.ReadString('\n')
		require.NoError(t, err, "the helper never said it held the lock")
		if strings.TrimSpace(line) == "held" {
			break
		}
	}

	_, err = Open(dir)
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, state.CodeLocked), "another process holds it: %v", err)
	assert.Contains(t, err.Error(), fmt.Sprintf("held by process %d", holder.Process.Pid))

	// the holder is killed without closing anything
	require.NoError(t, holder.Process.Signal(syscall.SIGKILL))
	_ = holder.Wait()
	s, err := Open(dir)
	require.NoError(t, err, "its holder gone, the directory opens at once: there is no stale lock")
	require.NoError(t, s.Close())
	// the file still says who held it last, and that decided nothing
	held, _ := os.ReadFile(filepath.Join(dir, "lock"))
	assert.Contains(t, string(held), "held by process")
}

// TestHelperHoldsTheLock is the other process of the test above. Run by
// itself it does nothing.
func TestHelperHoldsTheLock(t *testing.T) {
	dir := os.Getenv("STATE_LOCK_HELPER_DIR")
	if dir == "" {
		return
	}
	if _, err := Open(dir); err != nil {
		fmt.Println("failed:", err)
		os.Exit(1)
	}
	fmt.Println("held")
	// until the parent kills this process, or closes its end
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	os.Exit(0)
}

// A directory written by a newer engine is refused, naming both versions.
// An older engine never guesses at a newer format.
func TestANewerDirectoryIsRefused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	require.NoError(t, mustOpen(t, dir).Close())
	require.NoError(t, os.WriteFile(filepath.Join(dir, "version"), []byte("7\n"), 0o600))
	_, err := Open(dir)
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, state.CodeNewer), "%v", err)
	assert.Contains(t, err.Error(), "version 7")
	assert.Contains(t, err.Error(), fmt.Sprintf("version %d", state.Version))
	// and the refusal let go of the lock
	require.NoError(t, os.WriteFile(filepath.Join(dir, "version"), fmt.Appendf(nil, "%d\n", state.Version), 0o600))
	require.NoError(t, mustOpen(t, dir).Close())

	for _, bad := range []string{"", "one\n", "0\n", "-3\n"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "version"), []byte(bad), 0o600))
		_, err := Open(dir)
		assert.Error(t, err, "a version file holding %q", bad)
	}
}

// An older directory is migrated forward when it is opened: each step in
// order, the version recorded after each, before anything else is read.
// There is one format today and no step; the machinery is held to its
// behaviour from this first release, so that the first step ever written
// lands on something tested.
func TestAnOlderDirectoryIsMigratedForwardStepByStep(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := mustOpen(t, dir) // written as version 1
	_, _, err := s.CreateProcess(bg, statetest.Sample("p1"))
	require.NoError(t, err)
	require.NoError(t, s.Close())

	var ran []string
	version := func() string {
		raw, _ := os.ReadFile(filepath.Join(dir, "version"))
		return strings.TrimSpace(string(raw))
	}
	steps := map[int]migration{
		1: func(d string) error {
			ran = append(ran, "1 to 2, at version "+version())
			return os.WriteFile(filepath.Join(d, "added-in-2"), nil, 0o600)
		},
		2: func(d string) error {
			ran = append(ran, "2 to 3, at version "+version())
			_, err := os.Stat(filepath.Join(d, "added-in-2"))
			return err
		},
	}
	migrated, err := open(dir, osFS{}, 3, steps)
	require.NoError(t, err)
	assert.Equal(t, []string{"1 to 2, at version 1", "2 to 3, at version 2"}, ran, "each step in order, the version recorded between them")
	assert.Equal(t, "3", version())
	back, err := migrated.GetProcess(bg, "p1")
	require.NoError(t, err, "what was there is there after")
	assert.Equal(t, "p1", back.ID)
	require.NoError(t, migrated.Close())

	// opened again at the same version, nothing runs
	ran = nil
	again, err := open(dir, osFS{}, 3, steps)
	require.NoError(t, err)
	assert.Empty(t, ran)
	require.NoError(t, again.Close())
}

// A step that fails stops the open with the reason. The version says where
// the directory stands, so the next open takes up at the step that failed.
func TestAMigrationThatFailsLeavesTheVersionWhereItStands(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	require.NoError(t, mustOpen(t, dir).Close())
	broken := errors.New("the step could not finish")
	fails := true
	var ran []int
	steps := map[int]migration{
		1: func(string) error { ran = append(ran, 1); return nil },
		2: func(string) error {
			ran = append(ran, 2)
			if fails {
				return broken
			}
			return nil
		},
	}
	_, err := open(dir, osFS{}, 3, steps)
	require.Error(t, err)
	assert.ErrorIs(t, err, broken)
	raw, _ := os.ReadFile(filepath.Join(dir, "version"))
	assert.Equal(t, "2\n", string(raw), "the first step is recorded, the second is not")

	fails = false
	s, err := open(dir, osFS{}, 3, steps)
	require.NoError(t, err, "the failed open let go of the lock")
	assert.Equal(t, []int{1, 2, 2}, ran, "the next open takes up at the step that failed")
	require.NoError(t, s.Close())

	// a version with no step to the next is the engine's defect, said plainly
	_, err = open(dir, osFS{}, 5, steps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no step from version 3 to 4")
}

// A directory that holds processes and says no version is not a state this
// engine wrote, and is not guessed at.
func TestADirectoryWithProcessesAndNoVersionIsRefused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "processes", "p1"), 0o700))
	_, err := Open(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "says no version")
}

// recordingFS is the real filesystem that also writes down what a record's
// write did, and can be told to stop one part of it.
type recordingFS struct {
	osFS
	did     []string
	failOn  string
	failErr error
}

func (r *recordingFS) note(what string) error {
	r.did = append(r.did, what)
	if what == r.failOn {
		return r.failErr
	}
	return nil
}

func (r *recordingFS) CreateTemp(dir string) (tempFile, error) {
	if err := r.note("create a file in " + filepath.Base(dir)); err != nil {
		return nil, err
	}
	f, err := r.osFS.CreateTemp(dir)
	if err != nil {
		return nil, err
	}
	return &recordingFile{tempFile: f, fs: r}, nil
}

func (r *recordingFS) Rename(from, to string) error {
	if err := r.note("rename it to " + filepath.Base(to)); err != nil {
		return err
	}
	return r.osFS.Rename(from, to)
}

func (r *recordingFS) SyncDir(dir string) error {
	if err := r.note("sync the directory " + filepath.Base(dir)); err != nil {
		return err
	}
	return r.osFS.SyncDir(dir)
}

type recordingFile struct {
	tempFile
	fs *recordingFS
}

func (f *recordingFile) Write(b []byte) (int, error) {
	if err := f.fs.note("write it"); err != nil {
		return 0, err
	}
	return f.tempFile.Write(b)
}

func (f *recordingFile) Sync() error {
	if err := f.fs.note("sync it"); err != nil {
		return err
	}
	return f.tempFile.Sync()
}

func (f *recordingFile) Close() error {
	f.fs.note("close it") //nolint:errcheck // a close is not a step a test stops
	return f.tempFile.Close()
}

// The durability rule, held to its order: a record is written to a file in
// tmp/, synced, renamed over the record, and the record's directory synced.
func TestARecordIsWrittenSyncedRenamedAndItsDirectorySynced(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	rec := &recordingFS{}
	s, err := open(dir, rec, state.Version, nil)
	require.NoError(t, err)
	defer s.Close()
	want := func(record, in string) []string {
		return []string{"create a file in tmp", "write it", "sync it", "close it", "rename it to " + record, "sync the directory " + in}
	}
	assert.Equal(t, want("version", "state"), rec.did, "the version itself is a record")

	rec.did = nil
	p, _, err := s.CreateProcess(bg, statetest.Sample("p1"))
	require.NoError(t, err)
	assert.Equal(t, want("meta.json", "p1"), rec.did)

	rec.did = nil
	p.Ports = []int{3000}
	require.NoError(t, s.SaveProcess(bg, p))
	assert.Equal(t, want("meta.json", "p1"), rec.did)

	rec.did = nil
	ref, err := s.PutBlob(bg, []byte("kept"))
	require.NoError(t, err)
	assert.Equal(t, want(ref, "blobs"), rec.did)
	rec.did = nil
	_, err = s.PutBlob(bg, []byte("kept"))
	require.NoError(t, err)
	assert.Empty(t, rec.did, "kept already: nothing is written twice")
}

// Whatever stops a record's write, and wherever, the record is whole: as it
// was before the write, or as it is after. A full disk, a crash before the
// rename and a crash after it are each tried at every step.
func TestAWriteThatStopsPartWayLeavesTheRecordWhole(t *testing.T) {
	stops := []string{"create a file in tmp", "write it", "sync it", "rename it to meta.json", "sync the directory p1"}
	for _, stop := range stops {
		t.Run(stop, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			rec := &recordingFS{}
			s, err := open(dir, rec, state.Version, nil)
			require.NoError(t, err)
			before, _, err := s.CreateProcess(bg, statetest.Sample("p1"))
			require.NoError(t, err)

			rec.failOn, rec.failErr = stop, syscall.ENOSPC
			after := before
			after.State, after.Exit, after.EndedAt = state.Exited, 3, statetest.T0.Add(60e9)
			err = s.SaveProcess(bg, after)
			require.Error(t, err)
			assert.True(t, fault.HasCode(err, "unavailable"), "%v", err)
			assert.ErrorIs(t, err, syscall.ENOSPC, "the cause is kept for the log")

			// the machine stops here: the state is opened again by another engine
			rec.failOn = ""
			require.NoError(t, s.Close())
			again := mustOpen(t, dir)
			back, err := again.GetProcess(bg, "p1")
			require.NoError(t, err, "the record is readable")
			if stop == "sync the directory p1" {
				assert.Equal(t, after, back, "the rename had happened: the record is the new one, whole")
			} else {
				assert.Equal(t, before, back, "the rename had not happened: the record is the old one, whole")
			}
			assert.Empty(t, again.Damaged(), "nothing was half written")
			left, _ := os.ReadDir(filepath.Join(dir, "tmp"))
			assert.Empty(t, left, "what was on its way to a rename is gone")
		})
	}
}

// A file left in tmp/ by an engine that stopped between a write and its
// rename is removed at the next open, and is never read as a record.
func TestFilesLeftOnTheirWayToARenameAreRemovedAtOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := mustOpen(t, dir)
	_, _, err := s.CreateProcess(bg, statetest.Sample("p1"))
	require.NoError(t, err)
	require.NoError(t, s.Close())
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tmp", "record-123"), []byte(`{"id":"p1","state":"exi`), 0o600))

	again := mustOpen(t, dir)
	left, _ := os.ReadDir(filepath.Join(dir, "tmp"))
	assert.Empty(t, left)
	back, err := again.GetProcess(bg, "p1")
	require.NoError(t, err)
	assert.Equal(t, state.Running, back.State)
}

// A record that cannot be read is never guessed at: it is set aside whole
// at open, said, and the rest of the state works.
func TestARecordThatCannotBeReadIsSetAsideAndSaid(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := mustOpen(t, dir)
	for _, id := range []string{"p1", "p2", "p3"} {
		_, _, err := s.CreateProcess(bg, statetest.Sample(id))
		require.NoError(t, err)
	}
	require.NoError(t, s.AppendOutput(bg, "p2", []byte("what p2 printed\n")))
	require.NoError(t, s.Close())
	// half a record, as a filesystem with no atomic rename might leave; and a record of another process
	require.NoError(t, os.WriteFile(filepath.Join(dir, "processes", "p2", "meta.json"), []byte(`{"id":"p2","state":"run`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "processes", "p3", "meta.json"), []byte(`{"id":"p1","state":"running","command":"x","started_at":"2026-11-12T09:00:00Z"}`), 0o600))

	again := mustOpen(t, dir)
	assert.ElementsMatch(t, []string{"p2", "p3"}, again.Damaged())
	list, err := again.ListProcesses(bg)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, "p1", list[0].ID)
	_, err = again.GetProcess(bg, "p2")
	assert.True(t, fault.HasCode(err, state.CodeProcessNotFound))
	kept, err := os.ReadFile(filepath.Join(dir, "damaged", "p2", "output"))
	require.NoError(t, err, "set aside whole, its output with it, for a person to look at")
	assert.Equal(t, "what p2 printed\n", string(kept))

	// the id is free again, and a second damaged record of the same id does not write over the first
	_, created, err := again.CreateProcess(bg, statetest.Sample("p2"))
	require.NoError(t, err)
	assert.True(t, created)
	require.NoError(t, again.Close())
	require.NoError(t, os.WriteFile(filepath.Join(dir, "processes", "p2", "meta.json"), []byte(`not json`), 0o600))
	third := mustOpen(t, dir)
	assert.Equal(t, []string{"p2"}, third.Damaged())
	_, err = os.Stat(filepath.Join(dir, "damaged", "p2.1"))
	assert.NoError(t, err)
}

// A blob that does not hold what its name says is not handed out.
func TestABlobThatIsNotWhatItsNameSaysIsRefused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := mustOpen(t, dir)
	ref, err := s.PutBlob(bg, []byte("the diff"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "blobs", ref), []byte("something else"), 0o600))
	_, err = s.GetBlob(bg, ref)
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, "internal"), "%v", err)
}
