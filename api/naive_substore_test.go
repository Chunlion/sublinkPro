package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"sublink/models"

	"gopkg.in/yaml.v3"
)

// The sidecar is mocked; this verifies the actual share handler's REST contract
// and capability filter, not the output of an installed version of Sub-Store.
func TestNaiveSubStoreStructuredBridge(t *testing.T) {
	setupClientsAPITestDB(t)
	sub, _ := createClientSubscriptionFixture(t, writeTestClashTemplate(t), "", "target-bridge", "bridge-token", "keep")
	sub.Nodes = nil
	for _, input := range []struct{ name, link string }{
		{"secure", "naive+quic://demo:fake@secure.example.test:443?sni=front.example.test&extra-headers=X-Test%3A+west&udp=true&udp-over-tcp=true&udp-over-tcp-version=2#secure"},
		{"timeout", "naive+https://demo:fake@timeout.example.test:443?idle-timeout=7&tunnel-timeout=16#timeout"},
		{"clear", "naive+http://demo:fake@clear.example.test:80#clear"},
		{"extended", "naive+https://demo:fake@extension.example.test:443#extended"},
	} {
		node := models.Node{Name: input.name, LinkName: input.name, Link: input.link, Protocol: "naive", Source: "manual"}
		if input.name == "extended" {
			node.ClashExtra = "future-naive-option: retained\n"
		}
		if err := node.Add(); err != nil {
			t.Fatal(err)
		}
		sub.Nodes = append(sub.Nodes, node)
	}
	if err := sub.AddNode(); err != nil {
		t.Fatal(err)
	}
	type request struct{ Data, Client string }
	captured := make(chan request, 1)
	var oldSidecar atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req request
		if r.Method != http.MethodPost || r.URL.Path != "/api/proxy/parse" || json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "unexpected bridge request", http.StatusBadRequest)
			return
		}
		select {
		case captured <- req:
		default:
			http.Error(w, "unexpected unconsumed request", http.StatusInternalServerError)
			return
		}
		var source struct {
			Proxies []map[string]any `yaml:"proxies"`
		}
		if yaml.Unmarshal([]byte(req.Data), &source) != nil {
			http.Error(w, "invalid source YAML", http.StatusBadRequest)
			return
		}
		var body []byte
		switch req.Client {
		case "JSON":
			if oldSidecar.Load() {
				body = []byte(`[]`)
			} else {
				body, _ = json.Marshal(source.Proxies)
			}
		case "sing-box":
			rows := []map[string]any{}
			for _, p := range source.Proxies {
				rows = append(rows, map[string]any{"type": p["type"], "tag": p["name"], "server": p["server"], "server_port": p["port"]})
			}
			body, _ = json.Marshal(map[string]any{"outbounds": rows})
		case "ClashMeta", "Stash":
			body, _ = yaml.Marshal(source)
		default:
			body = []byte("[Proxy]\n# fixture output\n")
		}
		out := string(body)
		if err := json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]string{"par_res": out}}); err != nil {
			t.Errorf("mock response: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	saveSubStoreSettings(t, server.URL, []string{"json", "clashmeta", "sing-box", "stash", "loon"})
	for _, tc := range []struct {
		query, target    string
		secure, extended bool
	}{
		{"json", "JSON", true, true}, {"clashmeta", "ClashMeta", true, true},
		{"sing-box", "sing-box", true, false}, {"stash", "Stash", true, false},
		{"loon", "Loon", false, false},
	} {
		t.Run(tc.query, func(t *testing.T) {
			res := performClientRequest(t, http.MethodGet, "/c/?token=bridge-token&client="+tc.query)
			if res.Code != http.StatusOK || res.Body.Len() == 0 {
				t.Fatalf("conversion did not return a usable body: status %d", res.Code)
			}
			var req request
			select {
			case req = <-captured:
			default:
				t.Fatal("sidecar received no request")
			}
			if req.Client != tc.target {
				t.Fatalf("target = %s, want %s", req.Client, tc.target)
			}
			var source struct {
				Proxies []map[string]any `yaml:"proxies"`
			}
			if err := yaml.Unmarshal([]byte(req.Data), &source); err != nil {
				t.Fatal(err)
			}
			byHost := map[string]map[string]any{}
			for _, proxy := range source.Proxies {
				if host, ok := proxy["server"].(string); ok {
					byHost[host] = proxy
				}
			}
			secure, hasSecure := byHost["secure.example.test"]
			timeout, hasTimeout := byHost["timeout.example.test"]
			_, hasClear := byHost["clear.example.test"]
			if hasSecure != tc.secure || hasTimeout != tc.extended || hasClear != tc.extended {
				t.Fatalf("lossy or missing proxy in %s bridge (QUIC=%v, timeout=%v, HTTP=%v)", tc.target, hasSecure, hasTimeout, hasClear)
			}
			ext, hasExt := byHost["extension.example.test"]
			if hasExt != tc.extended || (hasExt && ext["future-naive-option"] != "retained") {
				t.Fatal("unknown retained source settings were silently lost or sent to an incompatible target")
			}
			if tc.secure && (secure["type"] != "naive" || secure["protocol"] != "quic" || secure["sni"] != "front.example.test" || secure["extra-headers"] != "X-Test: west" || secure["udp"] != true || secure["udp-over-tcp"] != true || secure["udp-over-tcp-version"] != 2) {
				t.Fatal("structured QUIC, TLS, headers or UDP settings did not reach the converter")
			}
			if tc.extended && (timeout["idle-timeout"] != 7 || timeout["tunnel-timeout"] != 16) {
				t.Fatal("Mihomo-only fields did not reach a lossless conversion target")
			}
		})
	}
	t.Run("old sidecar silently drops Naive", func(t *testing.T) {
		oldSidecar.Store(true)
		res := performClientRequest(t, http.MethodGet, "/c/?token=bridge-token&client=json")
		if res.Code != http.StatusBadGateway || !strings.Contains(res.Body.String(), "Sub-Store") || strings.Contains(res.Body.String(), "fake") {
			t.Fatalf("silent or unsafe old sidecar result: status %d", res.Code)
		}
	})
}
