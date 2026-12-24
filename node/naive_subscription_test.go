package node

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"sublink/models"
	"sublink/node/protocol"
)

// Exercise the airport's link -> internal proxy -> persisted link pipeline,
// not just the standalone URI codec.
func TestNaiveAirportImportRefreshAndDedup(t *testing.T) {
	setupSubscriptionCountryBackfillTestDB(t)
	airport := &models.Airport{Name: "naive-test", URL: "https://sub.example.test/list", Enabled: true}
	if err := airport.Add(); err != nil {
		t.Fatal(err)
	}
	const h2 = "naive+https://test:p%40ss%3Aword@[2001:db8::8]:443#First"
	const quic = "naive+quic://test:p%40ss%3Aword@[2001:db8::8]:443#Second"
	const ordinary = "https://test:p%40ss%3Aword@[2001:db8::8]:443#Ordinary"
	payload := strings.Join([]string{h2, quic, ordinary}, "\n")
	sync := func(raw string) map[string]models.Node {
		t.Helper()
		proxies, err := parseClashProviderPayload([]byte(raw))
		if err != nil || len(proxies) != 3 {
			t.Fatalf("provider decoded %d instead of 3 nodes (error: %v)", len(proxies), err != nil)
		}
		if _, err := scheduleClashToNodeLinks(context.Background(), airport.ID, proxies, airport.Name, nil, nil, false); err != nil {
			t.Fatal(err)
		}
		rows, err := models.ListBySourceID(airport.ID)
		if err != nil || len(rows) != 3 {
			t.Fatalf("airport stored %d instead of 3 nodes (error: %v)", len(rows), err != nil)
		}
		byName := map[string]models.Node{}
		for _, row := range rows {
			byName[row.LinkName] = row
		}
		return byName
	}
	initial := sync(payload)
	for _, name := range []string{"First", "Second", "Ordinary"} {
		row := initial[name]
		if row.ID == 0 || row.ContentHash == "" {
			t.Fatalf("missing ID or hash for %s", name)
		}
	}
	if initial["First"].Protocol != "naive" || initial["Second"].Protocol != "naive" || initial["Ordinary"].Protocol == "naive" {
		t.Fatal("HTTPS, QUIC or ordinary HTTPS misclassified on import")
	}
	if initial["First"].ContentHash == initial["Second"].ContentHash || initial["Ordinary"].ContentHash == initial["First"].ContentHash {
		t.Fatal("distinct transports or protocols collapsed to one connection")
	}
	again := sync(base64.StdEncoding.EncodeToString([]byte(payload)))
	for name, row := range initial {
		if again[name].ID != row.ID || again[name].ContentHash != row.ContentHash {
			t.Fatalf("equivalent base64 subscription changed the identity of %s", name)
		}
	}
	if err := models.UpdateNodeFields(initial["First"].ID, map[string]any{"name": "local remark", "name_mode": models.NodeNameModeRemark}); err != nil {
		t.Fatal(err)
	}
	updated := sync(strings.Replace(payload, "p%40ss%3Aword", "rotated", 1))
	row := updated["First"]
	if row.ID != initial["First"].ID || row.Name != "local remark" || row.ContentHash == initial["First"].ContentHash {
		t.Fatal("credential rotation lost the existing row/remark or kept its stale connection hash")
	}
	proxy, err := protocol.LinkToProxy(protocol.Urls{Url: row.Link}, protocol.OutputConfig{})
	if err != nil || proxy.Password != "rotated" {
		t.Fatal("updated credentials did not reach the stored node's outbound")
	}
}

func TestNaiveAirportJSONPartialRefreshRetainsOnlyWhenIncomplete(t *testing.T) {
	setupSubscriptionCountryBackfillTestDB(t)
	const good = `{"type":"naive","tag":"keep","server":"one.example.test","server_port":443,"tls":{"enabled":true}}`
	const prior = `{"type":"naive","tag":"old","server":"two.example.test","server_port":443,"tls":{"enabled":true}}`
	const unknown = `{"type":"naive","tag":"old","server":"two.example.test","server_port":443,"tls":{"enabled":true,"certificate_path":"local.pem"}}`
	const routing = `{"type":"selector","tag":"pick","outbounds":["keep"]},{"type":"direct","tag":"direct"}`
	var payload atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		body, ok := payload.Load().(string)
		if !ok {
			t.Error("test payload not initialized")
			http.Error(w, "fixture not ready", http.StatusInternalServerError)
			return
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Errorf("write test payload: %v", err)
		}
	}))
	defer server.Close()
	airport := newAirportSyncTestAirport(t, "naive-json", server.URL)
	sync := func(entries string) []models.Node {
		t.Helper()
		payload.Store(`{"outbounds":[` + entries + `]}`)
		mustLoadAirportSyncTest(t, airport, nil)
		return fetchAirportSyncTestRows(t, airport.ID)
	}
	before := sync(good + "," + prior + "," + routing)
	if len(before) != 2 {
		t.Fatalf("first import: got %d nodes, want 2", len(before))
	}
	partial := sync(good + "," + unknown + "," + routing)
	if len(partial) != 2 || before[0].ID != partial[0].ID || before[1].ID != partial[1].ID {
		t.Fatal("unrepresentable local trust configuration dropped a cached node")
	}
	after := sync(good + "," + routing)
	if len(after) != 1 || after[0].LinkName != "keep" {
		t.Fatal("routing-only outbounds prevented stale node cleanup on a complete refresh")
	}
}
