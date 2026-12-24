package main

import (
	"regexp"
	"strings"
)

var portableMediaID = regexp.MustCompile(`^media-[0-9a-f]{64}$`)
var portableJobID = regexp.MustCompile(`^[0-9a-f]{32}$`)
var portableToken = regexp.MustCompile(`^[0-9a-f]{64}$`)
var portableName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}\.cloudos\.(qcow2|index)$`)

type portableRequest struct {
	Operation string
	System    string
	Device    string
	File      string
	Token     string
	Job       string
}

type portableStatus struct {
	JobID     string `json:"jobId"`
	State     string `json:"state"`
	Phase     string `json:"phase"`
	Completed int64  `json:"completedBytes"`
	Total     int64  `json:"totalBytes"`
	Message   string `json:"message,omitempty"`
}

func parsePortableRequest(verb string, args []string) (portableRequest, error) {
	var req portableRequest
	if len(args) == 0 || !validNativeID(args[0]) || !strings.HasPrefix(verb, "desktop-portable-") {
		return req, errNativeArguments
	}
	req.Operation, req.System = strings.TrimPrefix(verb, "desktop-portable-"), args[0]
	switch req.Operation {
	case "devices":
		if len(args) == 1 {
			return req, nil
		}
	case "list", "export", "preview", "import":
		want := map[string]int{"list": 2, "export": 2, "preview": 3, "import": 4}[req.Operation]
		if len(args) != want || !portableMediaID.MatchString(args[1]) {
			break
		}
		req.Device = args[1]
		if want >= 3 {
			if !portableName.MatchString(args[2]) || !validNativeID(strings.Split(args[2], ".")[0]) {
				break
			}
			req.File = args[2]
		}
		if want == 4 {
			if !portableToken.MatchString(args[3]) {
				break
			}
			req.Token = args[3]
		}
		return req, nil
	case "status", "cancel":
		if len(args) == 2 && portableJobID.MatchString(args[1]) {
			req.Job = args[1]
			return req, nil
		}
	}
	return portableRequest{}, errNativeArguments
}
