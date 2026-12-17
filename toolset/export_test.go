package toolset

import (
	"context"

	"github.com/loaapp/workspace/tool"
)

// Said is, for each engine code that has a row, the contract's code it is
// said as; Accounted the engine codes no tool's caller meets, with why.
func Said() map[string]string {
	out := map[string]string{}
	for from, r := range rows {
		out[from] = r.code
	}
	return out
}

func Accounted() map[string]string { return notATools }

// BackgroundNext is the line a shell result carries for a background
// start.
func BackgroundNext(id string, watches []string) string { return backgroundNext(id, watches) }

// ShellFacts and ShellDescription are what shell's description is said
// from, and the saying of it.
type ShellFacts = shellFacts

func ShellDescription(f ShellFacts) string { return shellDescription(f) }

// HeldPort is the line a shell result carries when a command could not
// bind a port a process of the workspace holds.
func HeldPort(command, output string, holders map[int]string) string {
	return heldPort(command, output, holders)
}

// RefusedInGit says what a command printed holds git's complaint that it
// could not change the repository's metadata.
func RefusedInGit(output string) bool { return refusedInGit(output) }

// NewJoined is New, with joined told how many calls wait in the changing
// tools' queue each time a call joins it.
func NewJoined(cfg Config, joined func(n int)) (*tool.Registry, error) {
	reg, s, err := build(cfg)
	if err != nil {
		return nil, err
	}
	s.changes.queue.joined = joined
	return reg, nil
}

// NewLooked is New, with looked told when a write or a change has looked at
// its files and is about to hand its change to the engine.
func NewLooked(cfg Config, looked func(name string)) (*tool.Registry, error) {
	reg, s, err := build(cfg)
	if err != nil {
		return nil, err
	}
	s.looked = looked
	return reg, nil
}

// Refuse is what a caller of the tool named is told of err: the engine's
// failure, said by the table of rows.
func Refuse(cfg Config, name string, err error) *tool.Refusal {
	_, s, berr := build(cfg)
	if berr != nil {
		panic(berr)
	}
	return s.refuse(context.Background(), name, err)
}
