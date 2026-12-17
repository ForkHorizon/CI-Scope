package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/forkhorizon/ci-scope/agent/controlplane"
	"github.com/forkhorizon/ci-scope/agent/protocol"
)

func TestEnrollDeviceUsesIssuerHeaderAndDoesNotRequireSessionCredentialProof(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != EnrollmentPath || request.Header.Get("x-ci-scope-enrollment-issuer") != "issuer-secret" {
			t.Fatalf("unexpected enrollment request: %s %q", request.URL.Path, request.Header.Get("x-ci-scope-enrollment-issuer"))
		}
		var envelope protocol.ServerRequestEnvelope
		if err := json.NewDecoder(request.Body).Decode(&envelope); err != nil {
			t.Fatal(err)
		}
		writeSessionResponse(writer, envelope, 0, map[string]any{"credentialId": "credential-1"})
	}))
	defer server.Close()
	plane, err := controlplane.NewHTTPControlPlane(server.URL, server.Client(), "")
	if err != nil {
		t.Fatal(err)
	}
	credentialID, err := EnrollDevice(context.Background(), plane, EnrollmentConfig{
		Token: "token.secret", DeviceSecret: "device-secret", CredentialID: "credential-1",
		MachineID: "machine-1", BootID: "boot-1", AgentInstanceID: "agent-1", SessionRequestID: "request-1",
		SessionID: "session-1", PoolIdentity: "runner-pool", IssuerSecret: "issuer-secret",
	})
	if err != nil || credentialID != "credential-1" {
		t.Fatalf("enrollment result = %q, error = %v", credentialID, err)
	}
}

func writeSessionResponse(writer http.ResponseWriter, request protocol.ServerRequestEnvelope, revision uint64, payload any) {
	bytes, _ := json.Marshal(payload)
	writer.Header().Set("content-type", "application/json")
	writer.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(writer).Encode(protocol.ServerResponseEnvelope{ProtocolVersion: protocol.ServerProtocolVersion, RequestID: request.RequestID, OperationID: request.RequestID, ServerRevision: revision, Outcome: "accepted", RetryAfterMs: nil, Payload: bytes})
}
