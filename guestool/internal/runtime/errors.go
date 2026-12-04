package runtime

import "errors"

var (
	ErrUnknownTool     = errors.New("unknown runtime tool")
	ErrInvalidArgument = errors.New("invalid command argument")
	ErrCommandFailed   = errors.New("runtime command failed")
	ErrCommandTimeout  = errors.New("runtime command timed out")
)
