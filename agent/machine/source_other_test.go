//go:build !darwin || !cgo

// Tests that a build without a signal source reads nothing.
package machine

import "testing"

func TestABuildWithoutSignalsReadsNothing(t *testing.T) {
	if err := NewSource().Run(t.Context(), func(s Signals) { t.Errorf("delivered %+v", s) }); err == nil {
		t.Fatal("no error")
	}
}
