package core

import (
	"errors"
	"strings"
)

type WorkPermit struct {
	Work  RemoteAssignment
	Error string
	Final bool
}

// Err is why the host at the other end of a permit did not start the work, typed as that host's own error was.
func (p WorkPermit) Err() error { return StartRefusal(p.Error, p.Final) }

// StartRefusal is the error another host sent back as text for work it did not start: a deferral for machine capacity stays a
// deferral, so the work waits rather than failing.
func StartRefusal(msg string, final bool) error {
	switch {
	case msg == "":
		return nil
	case strings.HasPrefix(msg, deferredPrefix):
		return &LaunchDeferred{Reason: strings.TrimPrefix(msg, deferredPrefix)}
	case final:
		return Final(errors.New(msg))
	}
	return errors.New(msg)
}
