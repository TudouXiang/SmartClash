package smartclash

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandoffReadsWithoutReplayingWrites(t *testing.T) {
	dir := apiTempDir(t)
	// Stop the election timer to force the precise interval after an owner
	// exits but before the next scheduled tick.
	owner := Join(dir, 17890)
	peer := Join(dir, 17890)
	t.Cleanup(peer.Close)
	peer.cancel()
	<-peer.done
	owner.Close()
	path := "/api/smartclash?dnsPlan=1"
	write := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"revision":"initial","policy":{"version":1,"gatewayDomains":["example.com"],"privateDomains":[]}}`))
	response := httptest.NewRecorder()
	peer.ServeHTTP(response, write)
	if response.Code != 503 || peer.owner != nil {
		t.Fatal("ambiguous write retried")
	}
	response = httptest.NewRecorder()
	peer.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	var d dnsDraft
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &d) != nil || d.Revision != "initial" || peer.owner == nil {
		t.Fatal("read did not acquire free profile or replayed write")
	}
	peer.Close()
	response = httptest.NewRecorder()
	peer.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	if response.Code != 503 || peer.owner != nil {
		t.Fatal("closed peer re-acquired a profile")
	}
}
