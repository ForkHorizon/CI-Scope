//go:build !darwin

// Stands in for the process table on systems the agent does not run jobs on.
package agent

import "errors"

func processTable() ([]process, error) {
	return nil, errors.New("the process table is read on macOS only")
}

func setBackground(int, bool) error { return errors.New("the background band is a part of macOS") }

func ownSession() int { return 0 }
