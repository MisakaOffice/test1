package factorynative

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"testing"
)

type fixtureRange struct {
	ctx context.Context
	url string
}

func (source fixtureRange) ReadAt(data []byte, offset int64) (int, error) {
	request, err := http.NewRequestWithContext(source.ctx, http.MethodGet, source.url, nil)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+int64(len(data))-1))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusPartialContent || response.ContentLength != int64(len(data)) {
		return 0, fmt.Errorf("unexpected fixture range response %s", response.Status)
	}
	return io.ReadFull(response.Body, data)
}

func TestAdoptedSealOfflineWindowsVolume(t *testing.T) {
	endpoint := os.Getenv("CLOUDOS_QA_VHDX_FIXTURE_PORT")
	if endpoint == "" {
		t.Skip("requires read-only VHDX fixture server")
	}
	port, err := strconv.ParseUint(endpoint, 10, 16)
	if err != nil || port == 0 {
		t.Fatal("invalid fixture port")
	}
	open := func(name string) chainSource {
		url := fmt.Sprintf("http://127.0.0.1:%d/%s", port, name)
		response, err := http.Head(url)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK || response.ContentLength <= 0 {
			t.Fatalf("missing fixture %s", name)
		}
		return chainSource{fixtureRange{t.Context(), url}, response.ContentLength}
	}
	files := [3]chainSource{open(baseName), open(activeName), open(blankName)}
	parent := os.Getenv("CLOUDOS_QA_VHDX_FIXTURE_PARENT")
	if !numberedVersionName(parent, "version-") {
		t.Fatal("invalid fixture parent")
	}
	chain, err := readAdoptedSealChain(t.Context(), files, []versionSource{{parent, open(parent)}})
	if err != nil {
		t.Fatal(err)
	}
	_, base, err := windowsVolume(chain.disks[0])
	if err != nil {
		t.Fatal(err)
	}
	_, active, err := windowsVolume(chain.disks[1])
	if err != nil || active != base {
		t.Fatalf("effective Windows volume differs from V0: %v", err)
	}
	if _, err := readFactoryChain(t.Context(), files, nil, true); err == nil {
		t.Fatal("fixture did not reproduce the original direct-parent failure")
	}
}
