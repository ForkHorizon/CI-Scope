package controlplane

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/forkhorizon/ci-scope/agent/protocol"
)

func decodeControlPlaneResponse(response *http.Response, body []byte, request protocol.ServerRequestEnvelope) (protocol.ServerResponseEnvelope, error) {
	var envelope protocol.ServerResponseEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		return decodeControlPlaneIngressError(response, body, request, err)
	}
	if err := envelope.ValidateFor(request); err != nil {
		return protocol.ServerResponseEnvelope{}, err
	}
	if response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices {
		return envelope, nil
	}
	return envelope, formatControlPlaneHTTPError(response.StatusCode, envelope)
}

func decodeControlPlaneIngressError(response *http.Response, body []byte, request protocol.ServerRequestEnvelope, decodeErr error) (protocol.ServerResponseEnvelope, error) {
	if response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices {
		return protocol.ServerResponseEnvelope{}, fmt.Errorf("decode control-plane response: %w", decodeErr)
	}
	var simple struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &simple); err == nil && simple.Error != "" {
		return protocol.ServerResponseEnvelope{
			ProtocolVersion: protocol.ServerProtocolVersion,
			RequestID:       request.RequestID,
			OperationID:     "none",
			Outcome:         "rejected",
			Error:           &protocol.ServerProtocolError{Code: simple.Error, Message: simple.Error, RequestID: request.RequestID},
		}, fmt.Errorf("control-plane returned HTTP %d (%s)", response.StatusCode, simple.Error)
	}
	if response.StatusCode >= http.StatusOK {
		return nonJSONControlPlaneError(response.StatusCode, request)
	}
	return protocol.ServerResponseEnvelope{}, fmt.Errorf("decode control-plane response: %w", decodeErr)
}

func nonJSONControlPlaneError(status int, request protocol.ServerRequestEnvelope) (protocol.ServerResponseEnvelope, error) {
	outcome := "rejected"
	if status == http.StatusTooManyRequests || status >= http.StatusInternalServerError {
		outcome = "retry"
	}
	code := fmt.Sprintf("http_%d", status)
	return protocol.ServerResponseEnvelope{
		ProtocolVersion: protocol.ServerProtocolVersion,
		RequestID:       request.RequestID,
		OperationID:     "none",
		Outcome:         outcome,
		Error:           &protocol.ServerProtocolError{Code: code, Message: "control-plane returned a non-JSON error response", RequestID: request.RequestID},
	}, fmt.Errorf("control-plane returned HTTP %d (%s)", status, code)
}

func formatControlPlaneHTTPError(status int, envelope protocol.ServerResponseEnvelope) error {
	if envelope.Error != nil && envelope.Error.Code != "" {
		if envelope.Error.RequestID != "" {
			return fmt.Errorf("control-plane returned HTTP %d (%s, request %s)", status, envelope.Error.Code, envelope.Error.RequestID)
		}
		return fmt.Errorf("control-plane returned HTTP %d (%s)", status, envelope.Error.Code)
	}
	return fmt.Errorf("control-plane returned HTTP %d", status)
}
