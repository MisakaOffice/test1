package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"

	"clouddesktop/guestool/internal/localipc"
	"clouddesktop/shared/fleet"
)

var usage = errors.New(`usage: guestoolctl status | tasks | diagnostics | accept ID | reject ID | end ID | configure < settings.json
accept reports that the user opened the local application; it does not launch or connect it.
configure requires administrator/root access and reads a settings object from stdin only.`)

type commands struct {
	status    func(context.Context) (fleet.LocalStatus, error)
	configure func(context.Context, fleet.Settings) error
	respond   func(context.Context, int64, string) error
}

func main() {
	client := commands{localipc.Status, localipc.Configure, localipc.Respond}
	if err := client.run(context.Background(), os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func (client commands) run(ctx context.Context, args []string, input io.Reader, output io.Writer) error {
	if len(args) == 0 {
		return usage
	}
	encoder := json.NewEncoder(output)
	switch args[0] {
	case "status", "tasks", "diagnostics":
		if len(args) != 1 {
			return usage
		}
		status, err := client.status(ctx)
		if err != nil {
			return localipc.ErrUnavailable
		}
		switch args[0] {
		case "tasks":
			return encoder.Encode(status.Tasks)
		case "diagnostics":
			return encoder.Encode(struct {
				Online    bool     `json:"online"`
				LastError string   `json:"last_error"`
				Logs      []string `json:"logs"`
			}{status.Terminal.Online, status.LastError, status.Logs})
		default:
			return encoder.Encode(status)
		}
	case "accept", "reject", "end":
		if len(args) != 2 {
			return usage
		}
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil || id <= 0 {
			return usage
		}
		if err := client.respond(ctx, id, args[0]); err != nil {
			if errors.Is(err, localipc.ErrDecision) {
				return localipc.ErrDecision
			}
			return localipc.ErrUnavailable
		}
	case "configure":
		if len(args) != 1 {
			return usage
		}
		data, err := io.ReadAll(io.LimitReader(input, 64<<10))
		if err != nil || len(data) >= 64<<10 {
			return localipc.ErrSettings
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		var settings *fleet.Settings
		if decoder.Decode(&settings) != nil || settings == nil || decoder.Decode(new(any)) != io.EOF {
			return localipc.ErrSettings
		}
		if err := client.configure(ctx, *settings); err != nil {
			if errors.Is(err, localipc.ErrUnavailable) {
				return localipc.ErrUnavailable
			}
			return localipc.ErrSettings
		}
	default:
		return usage
	}
	return encoder.Encode(struct {
		OK bool `json:"ok"`
	}{true})
}
