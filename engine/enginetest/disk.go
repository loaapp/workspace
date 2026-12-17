package enginetest

import (
	"errors"
	"io/fs"

	"github.com/loaapp/workspace/engine/files"
)

// ErrDisk is the failure a FailingDisk answers.
var ErrDisk = errors.New("the disk failed, as the test asked")

// FailingDisk is the machine's filesystem but for the calls Fail says to
// fail: it is asked of each, by its operation ("write", for a write and a
// create; "remove", "rename", "remove_dir", "sync_dir") and the absolute
// path, and answers ErrDisk where it says so. Nil Fail fails nothing. It is
// what a test hands an engine as Config.Disk.
type FailingDisk struct {
	files.OSDisk
	Fail func(op, abs string) bool
}

func (d FailingDisk) fails(op, abs string) bool { return d.Fail != nil && d.Fail(op, abs) }

func (d FailingDisk) Write(abs string, content []byte, mode fs.FileMode) error {
	if d.fails("write", abs) {
		return ErrDisk
	}
	return d.OSDisk.Write(abs, content, mode)
}

func (d FailingDisk) Create(abs string, content []byte, mode fs.FileMode) error {
	if d.fails("write", abs) {
		return ErrDisk
	}
	return d.OSDisk.Create(abs, content, mode)
}

func (d FailingDisk) Remove(abs string) error {
	if d.fails("remove", abs) {
		return ErrDisk
	}
	return d.OSDisk.Remove(abs)
}

func (d FailingDisk) Rename(from, to string) error {
	if d.fails("rename", from) {
		return ErrDisk
	}
	return d.OSDisk.Rename(from, to)
}

func (d FailingDisk) RemoveDir(abs string) error {
	if d.fails("remove_dir", abs) {
		return ErrDisk
	}
	return d.OSDisk.RemoveDir(abs)
}

func (d FailingDisk) SyncDir(abs string) error {
	if d.fails("sync_dir", abs) {
		return ErrDisk
	}
	return d.OSDisk.SyncDir(abs)
}
