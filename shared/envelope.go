// Package shared holds stateless utilities and cross-layer types (no business
// logic, no provider specifics, no global mutable state).
package shared

import (
	"encoding/json"
	"fmt"
)

// Envelope is the RPC response wrapper used on the plugin ABI.
type Envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *EnvelopeError  `json:"error,omitempty"`
}

type EnvelopeError struct {
	Code              string `json:"code"`
	Message           string `json:"message"`
	HTTPStatus        int    `json:"http_status,omitempty"`
	RetryAfterSeconds int    `json:"retry_after_seconds,omitempty"`
}

// OK wraps a value into a success envelope.
func OK(v any) ([]byte, error) {
	result, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(Envelope{OK: true, Result: result})
}

// Err builds an error envelope.
func Err(code, message string, httpStatus int) []byte {
	raw, _ := json.Marshal(Envelope{Error: &EnvelopeError{Code: code, Message: message, HTTPStatus: httpStatus}})
	return raw
}

// UpstreamErr builds an error envelope carrying upstream HTTP status + a retry
// hint, so the host can cooldown this credential and fail over (CPA 429 path).
func UpstreamErr(httpStatus, retryAfterSeconds int, message string) []byte {
	raw, _ := json.Marshal(Envelope{Error: &EnvelopeError{
		Code:              "upstream_http_error",
		Message:           message,
		HTTPStatus:        httpStatus,
		RetryAfterSeconds: retryAfterSeconds,
	}})
	return raw
}

// DecodeResult unmarshals the envelope's Result into v.
func DecodeResult(raw []byte, v any) error {
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return err
	}
	if !env.OK {
		if env.Error != nil {
			return fmt.Errorf("%s: %s", env.Error.Code, env.Error.Message)
		}
		return fmt.Errorf("host returned not-ok")
	}
	if len(env.Result) == 0 {
		return nil
	}
	return json.Unmarshal(env.Result, v)
}
