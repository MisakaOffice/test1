package main

import (
	"encoding/json"
	"errors"
	"io"
	"strings"

	cloudosruntime "clouddesktop/cloudos/core/internal/runtime"
)

type responseError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type responseEnvelope struct {
	Protocol int            `json:"protocol"`
	OK       bool           `json:"ok"`
	Command  string         `json:"command,omitempty"`
	Result   any            `json:"result,omitempty"`
	Error    *responseError `json:"error,omitempty"`
}

func emitResponse(stdout io.Writer, command string, result any, err error) int {
	if err != nil {
		status := 1
		if errors.Is(err, errNativeArguments) || errors.Is(err, errMediaArguments) || errors.Is(err, errLayerArguments) || strings.Contains(err.Error(), " requires ") {
			status = 2
		}
		var runtimeErr *cloudosruntime.Error
		if errors.As(err, &runtimeErr) && runtimeErr.Code != "" {
			return emitCodedError(stdout, command, runtimeErr.Code, err.Error(), status)
		}
		return emitError(stdout, command, err.Error(), status)
	}
	return emitSuccess(stdout, command, result)
}

func emitSuccess(w io.Writer, command string, result any) int {
	if err := json.NewEncoder(w).Encode(responseEnvelope{Protocol: 1, OK: true, Command: command, Result: result}); err != nil {
		return 1
	}
	return 0
}

func emitError(w io.Writer, command, message string, code int) int {
	return emitCodedError(w, command, "invalid-request", message, code)
}

func emitCodedError(w io.Writer, command, errorCode, message string, code int) int {
	_ = json.NewEncoder(w).Encode(responseEnvelope{
		Protocol: 1,
		Command:  command,
		Error:    &responseError{Code: errorCode, Message: message},
	})
	return code
}
