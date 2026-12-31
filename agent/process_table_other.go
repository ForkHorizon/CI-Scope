//go:build !darwin

// Stands in for the process table on systems the agent does not run jobs on.
package agent

import "errors"

func processTable() ([]process, error) {
	return nil, errors.New("the process table is read on macOS only")
}

func ownSession() int { return 0 }
