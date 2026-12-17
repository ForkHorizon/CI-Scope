package protocol

import "encoding/json"

type ServerRequestEnvelope struct {
	ProtocolVersion uint64                `json:"protocolVersion"`
	RequestID       string                `json:"requestId"`
	PayloadHash     string                `json:"payloadHash"`
	Identity        ServerMachineIdentity `json:"identity"`
	Fencing         ServerFencingFields   `json:"fencing"`
	Payload         json.RawMessage       `json:"payload"`
}

type ServerResponseEnvelope struct {
	ProtocolVersion uint64               `json:"protocolVersion"`
	RequestID       string               `json:"requestId"`
	OperationID     string               `json:"operationId"`
	ServerRevision  uint64               `json:"serverRevision"`
	Outcome         string               `json:"outcome"`
	RetryAfterMs    *uint64              `json:"retryAfterMs"`
	Payload         json.RawMessage      `json:"payload,omitempty"`
	Error           *ServerProtocolError `json:"error,omitempty"`
}

type ServerMachineIdentity struct {
	MachineID        string `json:"machineId"`
	BootID           string `json:"bootId"`
	AgentInstanceID  string `json:"agentInstanceId"`
	CredentialID     string `json:"credentialId,omitempty"`
	SessionRequestID string `json:"sessionRequestId,omitempty"`
	SessionID        string `json:"sessionId,omitempty"`
}

type ServerFencingFields struct {
	SessionEpoch           uint64  `json:"sessionEpoch"`
	FenceToken             string  `json:"fenceToken"`
	ExpectedServerRevision *uint64 `json:"expectedServerRevision,omitempty"`
}

type ServerProtocolError struct {
	Code         string `json:"code"`
	Message      string `json:"message"`
	RequestID    string `json:"requestId,omitempty"`
	RetryAfterMs uint64 `json:"retryAfterMs,omitempty"`
}
