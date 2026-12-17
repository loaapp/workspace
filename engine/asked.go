package engine

import (
	"encoding/json"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
)

// A call's id names one call with its arguments (docs/workspace-1.md §3.7),
// for the engine's own operations as for the contract's tools. A write, an
// edit (in either form) or a patch that carries an id keeps on its receipt a
// hash of what it asked (Asked); the same id sent again with the same hash is
// the call sent again, answered from the receipt with nothing done twice, and
// the same id with another hash is another call, refused (files.OtherCall,
// req.invalid.params) with nothing done. A receipt made before the engine's
// operations kept that hash cannot be told to be the same call, and an id
// that names one is refused in the same way: the safe side, as the
// contract's tools take it. The process operation is not held to it: a wait
// sends one id with other arguments by design (an ask, a watch, another
// ask). The operations that keep no receipt (commit, checkout, push, shell)
// are not held to it either.

// UnaskedFields are the names that are left out of what a call asked
// (Asked) wherever they appear at the top level of its arguments: what an
// embedder puts beside a call's arguments to say where it stood or how it
// waits, which may differ when it sends the same call again after a crash,
// and which says nothing of the change the call makes. Every other name is
// kept, shown among them: a different shown under the same id is a replay
// that is not the same, and the embedder hears it as a refusal.
var UnaskedFields = []string{
	// at is the head of the embedder's own record when it sent the call; it
	// may have moved before the call is sent again.
	"at",
	// call is the embedder's own name for the call it records, which the
	// call's id already says.
	"call",
	// asker is who asked for the call, which the call's id already pins to
	// one call.
	"asker",
	// confirm is a person's yes to the call, which may be given to a resend
	// and not to the first.
	"confirm",
	// timeout is how long the caller waits for the answer, not what the call
	// changes.
	"timeout",
}

// Asked is the hash of what a call of the operation op asked: op and its
// arguments decoded and encoded again (files.Asked, the one way a call is
// hashed), with the names of UnaskedFields left out of their top level, so
// that the same arguments spelled another way (their keys in another
// order, other white space, another number spelling of the same value) are
// the same call. No arguments are the same call as an empty object. An
// embedder may call it to test that a call it sends again asks the same.
func Asked(op string, args json.RawMessage) (string, error) {
	m := map[string]any{}
	if len(args) > 0 && string(args) != "null" {
		if err := json.Unmarshal(args, &m); err != nil {
			return "", fault.Invalid("the operation's args do not fit it: " + err.Error())
		}
	}
	for _, name := range UnaskedFields {
		delete(m, name)
	}
	return files.Asked(op, m)
}

// askedOf is Asked for a call that carries an id, and "" for one that
// carries none, whose change no receipt is looked up by.
func askedOf(call Call, op string, args json.RawMessage) (string, error) {
	if call.ID == "" {
		return "", nil
	}
	return Asked(op, args)
}
