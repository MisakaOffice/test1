package layerboot

import (
	"fmt"
	"strings"
)

const (
	successPrefix = "CLOUDOS_LAYERBOOT_OK:"
	rejectedLine  = "CLOUDOS_LAYERBOOT_LOADER_REJECTED"
	failurePrefix = "CLOUDOS_LAYERBOOT_PROBE_FAIL:"
)

func checkProbeSerial(serial string, exit int, nonce, wantRejection string, wantMissingTop bool) error {
	var success, wrongMarker, reject, missingTop, otherFailure int
	for _, value := range strings.Split(serial, "\n") {
		line := strings.TrimSuffix(value, "\r")
		switch {
		case line == successPrefix+nonce:
			success++
		case strings.Contains(line, successPrefix):
			wrongMarker++
		case wantRejection != "" && line == rejectedLine+":"+wantRejection:
			reject++
		case line == failurePrefix+"top":
			missingTop++
		case strings.HasPrefix(line, failurePrefix) || strings.HasPrefix(line, rejectedLine) || strings.Contains(line, "CLOUDOS_LAYERBOOT_LAUNCHER_FAIL"):
			otherFailure++
		}
	}
	if wantRejection == "" && exit == 33 && success == 1 && wrongMarker+reject+missingTop+otherFailure == 0 {
		return nil
	}
	if wantRejection != "" && exit == 35 && reject == 1 && success+wrongMarker+otherFailure == 0 &&
		(wantMissingTop && missingTop == 1 || !wantMissingTop && missingTop == 0) {
		return nil
	}
	return fmt.Errorf("unexpected QEMU exit %d or serial markers (success=%d, invalid=%d, rejected=%d, missing-top=%d, other-failures=%d)", exit, success, wrongMarker, reject, missingTop, otherFailure)
}
