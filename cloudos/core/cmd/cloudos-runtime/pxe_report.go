package main

import (
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"time"
)

var reportTicket = regexp.MustCompile(`^[A-Z2-7]{26}$`)

func reportURL(cmdline string) string {
	args := make(map[string]string)
	for field := range strings.FieldsSeq(cmdline) {
		key, value, _ := strings.Cut(field, "=")
		switch key {
		case "boot", "cloudos.pxe", "cloudos.report", "fetch":
			if _, found := args[key]; found {
				return ""
			}
			args[key] = value
		}
	}
	if args["boot"] != "live" || args["cloudos.pxe"] != "1" || !reportTicket.MatchString(args["cloudos.report"]) {
		return ""
	}
	address, ok := strings.CutPrefix(args["fetch"], "http://")
	if !ok {
		return ""
	}
	host, ok := strings.CutSuffix(address, ":9844/live/filesystem.squashfs")
	ip, err := netip.ParseAddr(host)
	if !ok || err != nil || !ip.Is4() || !ip.IsGlobalUnicast() {
		return ""
	}
	return "http://" + ip.String() + ":9844/report/" + args["cloudos.report"]
}

func reportPXE(endpoint, stage string) {
	if endpoint == "" {
		return
	}
	client := http.Client{Timeout: 750 * time.Millisecond, Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Post(endpoint, "text/plain", strings.NewReader(stage))
	if err == nil {
		response.Body.Close()
	}
}
