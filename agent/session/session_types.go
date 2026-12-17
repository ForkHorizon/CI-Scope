package session

import "github.com/forkhorizon/ci-scope/agent/protocol"

type SessionLifecycleConfig struct {
	MachineID        string
	BootID           string
	AgentInstanceID  string
	CredentialID     string
	SessionRequestID string
	SessionID        string
	ShadowToken      string
}

type SessionInfo struct {
	Identity protocol.ServerMachineIdentity
	Fencing  protocol.ServerFencingFields
	Revision uint64
}
