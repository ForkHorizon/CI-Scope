package agent

import (
	"context"

	"github.com/forkhorizon/ci-scope/agent/protocol"
)

type schedulerEnvelopeTransport interface {
	DoServerRequest(context.Context, string, protocol.ServerRequestEnvelope) (protocol.ServerResponseEnvelope, error)
}
