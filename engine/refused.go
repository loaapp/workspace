package engine

import (
	"cmp"
	"slices"
	"strconv"

	"github.com/loaapp/workspace/engine/proxy"
)

// What the workspace's proxy refused, kept as the proxy tells it: the host,
// the port and the rule. A tool layer says it in its own words, in a
// command's result (RefusedSince) and in what it reports of the workspace
// (RefusedHosts). The proxy has one endpoint for the workspace and cannot
// tell which command a connection was for.

// Refused is a host a command of the workspace asked its proxy for and was
// refused, and how many times.
type Refused struct {
	Host string
	Port int
	// Why is the rule that refused it (proxy.NotAllowed, proxy.NotReached,
	// proxy.NotAPort).
	Why   string
	Count int
}

// refusedKept is how many distinct refusals are kept between two reads,
// and how many distinct hosts are counted for the workspace's life.
const refusedKept = 64

func refusedKey(c proxy.Connection) string { return c.Host + ":" + strconv.Itoa(c.Port) }

// connection is what the proxy tells the engine of each connection it
// decides: a refusal is kept, and the embedder is told of every one.
func (e *Engine) connection(c proxy.Connection) {
	if !c.Allowed {
		l := e.l
		l.mu.Lock()
		key := refusedKey(c)
		for _, kept := range []map[string]*Refused{l.refusedNew, l.refusedAll} {
			if r := kept[key]; r != nil {
				r.Count++
			} else if len(kept) < refusedKept {
				kept[key] = &Refused{Host: c.Host, Port: c.Port, Why: c.Why, Count: 1}
			}
		}
		l.mu.Unlock()
	}
	if e.d.Connections != nil {
		e.d.Connections(c)
	}
}

// RefusedSince are the hosts the proxy refused since the last call of it,
// by host then port: what a command's result says of the time it ran. It
// is the workspace's, not one command's: with two commands running, a
// refusal is said to whoever reads first.
func (e *Engine) RefusedSince() []Refused {
	l := e.l
	l.mu.Lock()
	out := refusedList(l.refusedNew)
	l.refusedNew = map[string]*Refused{}
	l.mu.Unlock()
	slices.SortFunc(out, func(a, b Refused) int { return cmp.Or(cmp.Compare(a.Host, b.Host), cmp.Compare(a.Port, b.Port)) })
	return out
}

// RefusedHosts are the hosts the proxy refused since the engine was built,
// the most refused first, at most n.
func (e *Engine) RefusedHosts(n int) []Refused {
	l := e.l
	l.mu.Lock()
	out := refusedList(l.refusedAll)
	l.mu.Unlock()
	slices.SortFunc(out, func(a, b Refused) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Host, b.Host), cmp.Compare(a.Port, b.Port))
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

func refusedList(kept map[string]*Refused) []Refused {
	out := make([]Refused, 0, len(kept))
	for _, r := range kept {
		out = append(out, *r)
	}
	return out
}
