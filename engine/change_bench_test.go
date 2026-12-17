package engine_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/state"
	statefiles "github.com/loaapp/workspace/engine/state/files"
)

// One small change through the whole path, as a tool makes it: the lock
// taken, the file verified, the receipt begun with what the file held, the
// file written, the receipt committed. The state is the real one, in files
// in a temporary directory, so every sync is made as the product makes it.
func BenchmarkAChange(b *testing.B) {
	benchmarkChanges(b, state.Retention{})
}

// The same change, with a state that keeps more receipts than the run
// makes, so that no receipt is pruned: beside BenchmarkAChange, what a
// change costs once a hundred receipts are kept and each new one removes
// the oldest.
func BenchmarkAChangeWithNothingPruned(b *testing.B) {
	benchmarkChanges(b, state.Retention{Receipts: 1 << 30, Bytes: 1 << 40})
}

// benchmarkChanges makes b.N changes through the whole path, over a state in
// files that keeps receipts as keep says.
func benchmarkChanges(b *testing.B, keep state.Retention) {
	f := enginetest.NewFixture(b)
	dir := b.TempDir()
	st, err := statefiles.OpenKeeping(dir, keep)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = st.Close() })
	f.NewState = func(testing.TB) state.State { return st }
	sp, err := f.Open(b, "p.w1", enginetest.Open{})
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	shown := ""
	b.ResetTimer()
	for i := range b.N {
		tr, err := sp.Engine.Files()
		if err != nil {
			b.Fatal(err)
		}
		r, err := tr.Write(ctx, files.WriteArgs{Path: "notes.txt", Content: fmt.Sprintf("change %d\n", i), Shown: shown})
		if err != nil {
			b.Fatal(err)
		}
		shown = r.After
	}
}

// The same write by a Tree with no journal, for the cost of the change set
// beside it: no lock, no receipt, the file's own syncs only.
func BenchmarkAWriteWithoutTheChangeSet(b *testing.B) {
	tr, err := files.Open(files.Options{Root: b.TempDir()})
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	shown := ""
	b.ResetTimer()
	for i := range b.N {
		r, err := tr.Write(ctx, files.WriteArgs{Path: "notes.txt", Content: fmt.Sprintf("change %d\n", i), Shown: shown})
		if err != nil {
			b.Fatal(err)
		}
		shown = r.After
	}
}
