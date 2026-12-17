package gitws

import "context"

// FetchFollowingRedirects is FetchFrom with redirects followed, which a
// gated fetch never does: for the test that shows what a redirected
// request would carry.
func (g *Git) FetchFollowingRedirects(ctx context.Context, clone string, r Remote) (Fetched, error) {
	return g.fetchFrom(ctx, clone, r, "-c", "http.followRedirects=true")
}

// EmptyOutWith is emptyOut with the removal given: for a test that sees in what
// order what is taken away, and what is left where one fails.
func EmptyOutWith(dir string, remove func(string) error) error { return emptyOutWith(dir, remove) }

// SpanHolds is how many operations that make objects across several commands
// before they refer to them (a snapshot) hold the repository a work tree or a
// mirror is of now. A prune takes the hold exclusively, so it waits for them.
func SpanHolds(g *Git, dir string) int { return int(g.shared.objects(repoKey(dir)).spans.Load()) }

// OnPruneWait sets what is called when a prune has to wait for a git in flight.
func OnPruneWait(g *Git, f func()) { g.shared.onPruneWait = f }
