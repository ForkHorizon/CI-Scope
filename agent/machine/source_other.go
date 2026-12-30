//go:build !darwin || !cgo

// Stands in for the source where the signals cannot be read: another system, or a build without cgo.
package machine

import (
	"context"
	"errors"
)

type noSource struct{}

// NewSource gives a source that can read nothing, so an agent built for another system or without cgo never works.
func NewSource() Source { return noSource{} }

func (noSource) Run(context.Context, func(Signals)) error {
	return errors.New("this build of the agent has no signal source (it needs macOS and cgo)")
}
