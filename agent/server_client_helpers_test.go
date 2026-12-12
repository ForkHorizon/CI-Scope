// Test doubles for the signed server client, shared by the local gate tests.
package agent

import (
	"context"
	"encoding/json"
	"testing"
)

type schedulerEnvelopeTestPlane struct {
	request  ServerRequestEnvelope
	response ServerResponseEnvelope
}

func (p *schedulerEnvelopeTestPlane) DoServerRequest(_ context.Context, _ string, request ServerRequestEnvelope) (ServerResponseEnvelope, error) {
	p.request = request
	return p.response, nil
}

func newSchedulerTestServerClient(t *testing.T, plane *schedulerEnvelopeTestPlane) *SchedulerServerClient {
	t.Helper()
	client, err := NewSchedulerServerClient(
		plane,
		ServerMachineIdentity{MachineID: "machine-1", BootID: "boot-1", AgentInstanceID: "agent-1", SessionID: "session-1"},
		ServerFencingFields{SessionEpoch: 1, FenceToken: "fence-1"},
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func mustJSON(value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}
