// Tests for joining the release token the server sends in parts.
package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/forkhorizon/ci-scope/agent/protocol"
)

// A real installation token is longer than one protocol string, so the server sends it in parts.
func TestReleaseTokenJoinsParts(t *testing.T) {
	whole := "ghs_" + strings.Repeat("x", 386)
	plane := &schedulerEnvelopeTestPlane{response: protocol.ServerResponseEnvelope{Outcome: "completed", Payload: mustJSON(map[string]any{
		"type": "releases.token", "token": whole[:200], "tokenMore": []string{whole[200:]},
	})}}
	client, err := NewReleaseClient(newSchedulerTestServerClient(t, plane))
	if err != nil {
		t.Fatal(err)
	}
	token, err := client.Token(context.Background(), "job-1", "lease-1")
	if err != nil || token != whole {
		t.Fatalf("token length %d, err %v", len(token), err)
	}
}
