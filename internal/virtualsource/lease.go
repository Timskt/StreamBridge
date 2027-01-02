//go:build !lite && !liteweb

package virtualsource

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"time"

	"streambridge/internal/status"
)

const programLeaseDuration = 2 * time.Minute

// The control mutex guards one lease per shared channel, independently of
// the lifetime of its encoder. No timers, clients or request contexts retained.
type programControl struct {
	revision string
	owner    [sha256.Size]byte
	until    time.Time
}

func (op ProgramOperator) identity() [sha256.Size]byte {
	return sha256.Sum256(append(op.Credential[:], op.LeaseToken...))
}

func (c *programControl) owns(op ProgramOperator) bool {
	if op.LeaseToken == "" || c.until.IsZero() {
		return false
	}
	key := op.identity()
	return subtle.ConstantTimeCompare(c.owner[:], key[:]) == 1
}

func (c *programControl) expire(now time.Time) {
	if !c.until.IsZero() && !now.Before(c.until) {
		c.owner, c.until = [sha256.Size]byte{}, time.Time{}
		c.invalidate()
	}
}

func (c *programControl) invalidate() {
	if c.revision != "" {
		c.revision = rand.Text()
	}
}

func (c *programControl) describe(program *status.VirtualProgram, op ProgramOperator, now time.Time) {
	c.expire(now)
	program.ControlRevision = c.revision
	if !c.until.IsZero() {
		program.ControlLock = &status.ProgramLock{
			ExpiresAt: c.until.UTC().Format(time.RFC3339Nano), RemainingMS: c.until.Sub(now).Milliseconds(), Owned: c.owns(op),
		}
	}
}

func (cmd ProgramCommand) leaseOnly() bool {
	switch cmd.Action {
	case "lock", "unlock", "renew_lock", "takeover":
		return true
	}
	return false
}

// Validate before touching the lease or the media request. A request that
// lost its lease must never fall through to the unlocked legacy path.
func (c *programControl) authorize(cmd ProgramCommand, now time.Time) error {
	c.expire(now)
	if c.revision == "" {
		return ErrProgramUnavailable
	}
	if cmd.Takeover && cmd.Action != "backup" {
		return ErrProgramCommand
	}
	owned := c.owns(cmd.Operator)
	if !owned && (cmd.Operator.LeaseToken != "" || cmd.Action == "unlock" || cmd.Action == "renew_lock") {
		return ErrProgramLeaseLost
	}
	locked := !c.until.IsZero()
	takeover := cmd.Action == "takeover" || cmd.Takeover
	if locked && !owned && !takeover {
		return ErrProgramLocked
	}
	if cmd.ControlRevision != c.revision && (cmd.ControlRevision != "" || locked || cmd.leaseOnly() || takeover) {
		return ErrProgramConflict
	}
	if takeover && (!locked || owned) || cmd.Action == "lock" && locked {
		return ErrProgramConflict
	}
	if (takeover || cmd.Action == "lock") && cmd.Operator.Credential == [sha256.Size]byte{} {
		return ErrProgramCommand
	}
	return nil
}

// Commit only after all media checks have succeeded. Renewing an unchanged
// lease cannot invalidate a concurrently prepared transport operation.
func (s *Source) commitControl(cmd ProgramCommand, now time.Time) ProgramResult {
	c := &s.control.access
	op := cmd.Operator
	var issued string
	switch {
	case cmd.Action == "unlock":
		c.owner, c.until = [sha256.Size]byte{}, time.Time{}
	case cmd.Action == "lock" || cmd.Action == "takeover" || cmd.Takeover:
		issued = rand.Text()
		op.LeaseToken = issued
		c.owner = op.identity()
	}
	if cmd.Action != "renew_lock" {
		c.invalidate()
	}
	if issued != "" || !c.until.IsZero() {
		c.until = now.Add(programLeaseDuration)
	}
	return ProgramResult{VirtualProgram: s.programStatusLocked(op, now), LeaseToken: issued}
}
