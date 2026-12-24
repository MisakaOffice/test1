package desktop

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestFactoryImageFingerprints(t *testing.T) {
	base, child, family := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 32)
	fields := fmt.Sprintf(`"publishedRevision":2,"publishedReleaseId":"%s","lineageId":"%s","v0Sha256":"%s","contentSha256":"%s"`, strings.Repeat("d", 64), family, base, child)
	ctl := FactoryController{SystemID: "lab", Binding: "profile", Versioned: true, RunVersionHelper: func(_ context.Context, verb string) ([]byte, error) {
		return withFields(versionFixture(verb, "V1", "V0", false), fields), nil
	}, Reboot: func(context.Context) error { t.Fatal("unexpected reboot"); return nil }}
	reply, err := ctl.Do(t.Context(), Request{Action: "desktop-status"})
	if err != nil || reply.ImageUpdates == nil || reply.ImageUpdates.LineageID != family || reply.ImageUpdates.V0SHA256 != base || reply.ImageUpdates.ContentSHA256 != child {
		t.Fatal(reply, err)
	}
	for _, bad := range []string{strings.Replace(fields, child, "bad", 1), strings.Replace(fields, family, "", 1), `"lineageId":"foo"`} {
		if _, err := decodeVersionReceipt(withFields(versionFixture("baseline-status", "V1", "V0", false), bad), "lab", "baseline-status"); err == nil {
			t.Fatal("accepted invalid fingerprint", bad)
		}
	}
}
