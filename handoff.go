package wmlupdate

import (
	"context"

	"github.com/yxxbc/wmlUpdate/internal/engine"
)

// Handoff is a versioned, JSON-serializable installation inventory for another
// updater. It contains no credentials, executable instructions or trusted hashes.
type Handoff engine.Handoff

// ExportHandoff checks the host-confirmed installed version against local state.
// Stop all update writers before calling; the application lock is released on
// return. This does not disable WML, transfer trust or inspect installed bytes.
func (u *Updater) ExportHandoff(ctx context.Context, installedVersion string) (*Handoff, error) {
	h, err := u.engine.ExportHandoff(ctx, installedVersion)
	if err != nil {
		return nil, publicError(err)
	}
	return (*Handoff)(h), nil
}
