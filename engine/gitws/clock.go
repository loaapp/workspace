package gitws

import "time"

// Clock dates what git writes: every commit's author and committer dates
// come from it, never from the machine's clock.
type Clock interface {
	Now() time.Time
}
