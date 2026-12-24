package api

import (
	"context"
	"encoding/base64"
	"net/http/httptest"
	"strings"

	"github.com/gin-gonic/gin"
	"gopkg.in/yaml.v3"
	"net/http"
	"slices"
	"testing"

	"sublink/database"
	"sublink/models"
	"sublink/node/protocol"
)

// Use the same form and JSON handlers as Add Node and the raw-info editor.
func TestNaiveManualAddEditKeepsPasswordAndRemark(t *testing.T) {
	setupClientsAPITestDB(t)
	const link = "naive+https://user:test%3Apass%40word@example.test:8443#upstream"
	res := performFormRequest(t, NodeAdd, map[string]string{"link": link, "name": "local remark"})
	if parsed := decodeAPIResponse(t, res); parsed.Code != 200 {
		t.Fatalf("add failed: %s", parsed.Msg)
	}
	var row models.Node
	if err := database.DB.Where("name = ?", "local remark").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Protocol != "naive" || row.LinkPort != "8443" || row.LinkHost != "example.test" || row.ContentHash == "" {
		t.Fatal("manual add did not save connection identity")
	}
	info, err := protocol.ParseNodeLink(row.Link)
	if err != nil {
		t.Fatal(err)
	}
	info.Fields["Name"] = "new upstream"
	edit := performJSONRequest(t, UpdateNodeRawInfo, http.MethodPost, UpdateNodeRawRequest{NodeID: row.ID, Fields: info.Fields})
	if parsed := decodeAPIResponse(t, edit); parsed.Code != 200 {
		t.Fatalf("edit failed: %s", parsed.Msg)
	}
	var after models.Node
	if err := database.DB.First(&after, row.ID).Error; err != nil {
		t.Fatal(err)
	}
	proxy, err := protocol.LinkToProxy(protocol.Urls{Url: after.Link}, protocol.OutputConfig{})
	if err != nil || after.Name != "local remark" || after.LinkName != "new upstream" ||
		after.ContentHash != row.ContentHash || proxy.Password != "test:pass@word" || proxy.Type != "naive" {
		t.Fatal("metadata edit changed a connection setting, hash or local remark")
	}
}

func TestNaiveMixedClientSubscriptions(t *testing.T) {
	for _, tc := range []struct {
		client    string
		wantNaive bool
	}{{"mihomo", true}, {"clash", false}, {"surge", false}} {
		t.Run(tc.client, func(t *testing.T) {
			nodes := []models.Node{
				{ID: 1, Name: "Naive-H2", LinkName: "Naive-H2", Link: "naive+https://demo:fake@h2.example.test:443#Naive-H2", Protocol: "naive"},
				{ID: 2, Name: "Keep-SS", LinkName: "Keep-SS", Link: "ss://YWVzLTEyOC1nY206cGFzc0BleGFtcGxlLmNvbTo0NDM=#Keep-SS", Protocol: "ss"},
			}
			if tc.client != "surge" {
				nodes = append(nodes, models.Node{ID: 3, Name: "Via-Naive", LinkName: "Via-Naive", Link: "ss://YWVzLTEyOC1nY206cGFzc0BleGFtcGxlLm5ldDo0NDM=#Via-Naive", Protocol: "ss", DialerProxyNodeID: 1})
			}
			names := renderPreparedClientProxyNames(t, tc.client, "", nodes)
			if tc.client != "surge" && slices.Contains(names, "Via-Naive") != tc.wantNaive {
				t.Fatal("proxy with a Naive dialer was dropped or exported without its dependency")
			}
			if !slices.Contains(names, "Keep-SS") || slices.Contains(names, "Naive-H2") != tc.wantNaive {
				t.Fatalf("output proxies = %v; wanted compatible proxies only", names)
			}
		})
	}
}

func TestNaiveRawURIIsNotAnXrayOutbound(t *testing.T) {
	const naive = "naive+quic://demo:fake@h3.example.test:443#quic"
	const ordinary = "ss://YWVzLTEyOC1nY206cGFzc0BleGFtcGxlLmNvbTo0NDM=#keep"
	for _, target := range []string{"uri", "v2ray"} {
		t.Run(target, func(t *testing.T) {
			setupClientsAPITestDB(t)
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?client="+target, nil)
			prepared := preparedClientResponse{
				ClientType: target, Mode: clientResponseNormal, SubName: "mixed",
				Subscription: models.Subcription{Name: "mixed", Nodes: []models.Node{
					{ID: 1, Name: "quic", LinkName: "quic", Link: naive, Protocol: "naive"},
					{ID: 2, Name: "keep", LinkName: "keep", Link: ordinary, Protocol: "ss"},
				}},
			}
			renderPreparedLinkSubscription(c, prepared)
			body := recorder.Body.Bytes()
			if target == "v2ray" {
				var err error
				body, err = base64.StdEncoding.DecodeString(string(body))
				if err != nil {
					t.Fatal(err)
				}
			}
			links := strings.Fields(string(body))
			if !slices.Contains(links, ordinary) || slices.Contains(links, naive) != (target == "uri") {
				t.Fatalf("%s emitted an incorrect set of links", target)
			}
		})
	}
}

func TestNaiveStructuredImportRejectsLossyAndKeepsRepresentable(t *testing.T) {
	setupClientsAPITestDB(t)
	const entry = `{"type":"naive","tag":"imported","server":"example.test","server_port":9443,"username":"u","password":"fixture","quic":true,"tls":{"enabled":true,"server_name":"cert.example.test"},"extra_headers":{"X-Label":"one"},"udp_over_tcp":true}`
	raw := `{"outbounds":[` + entry + `,{"type":"naive","tag":"local-ca","server":"bad.example.test","server_port":443,"tls":{"enabled":true,"certificate_path":"/nonexistent-fixture.pem"}}]}`
	res := decodeAPIResponse(t, performFormRequest(t, NodeAdd, map[string]string{"link": raw}))
	if res.Code != 200 {
		t.Fatalf("valid subset not imported: %s", res.Msg)
	}
	var saved []models.Node
	if err := database.DB.Find(&saved).Error; err != nil {
		t.Fatal(err)
	}
	if len(saved) != 1 || saved[0].LinkName != "imported" || saved[0].Protocol != "naive" {
		t.Fatal("JSON import dropped a valid outbound or downgraded unsupported trust settings")
	}
	proxy, err := protocol.LinkToProxy(protocol.Urls{Url: saved[0].Link}, protocol.OutputConfig{})
	if err != nil || proxy.Sni != "cert.example.test" || proxy.Protocol != "quic" || !proxy.Udp || proxy.NaiveOptions == nil || proxy.NaiveOptions.UDPOverTCPVersion != 2 || proxy.NaiveOptions.ExtraHeaders != "X-Label: one" {
		t.Fatal("sing-box TLS, QUIC, headers or default UoT v2 changed during import")
	}
	yaml := "proxies:\n  - {name: other-format, type: naive, server: example.test, port: 9443, username: u, password: fixture, protocol: quic, sni: cert.example.test, extra-headers: 'X-Label: one', udp: true, udp-over-tcp: true, udp-over-tcp-version: 2}\n"
	_ = performFormRequest(t, NodeAdd, map[string]string{"link": yaml})
	var total int64
	if err := database.DB.Model(&models.Node{}).Count(&total).Error; err != nil || total != 1 {
		t.Fatal("same node imported from JSON and YAML was not deduplicated")
	}
	other := strings.Replace(yaml, "server: example.test", "server: second.example.test", 1)
	if r := decodeAPIResponse(t, performFormRequest(t, NodeAdd, map[string]string{"link": other})); r.Code != 200 {
		t.Fatalf("separate valid YAML connection rejected: %s", r.Msg)
	}
	if err := database.DB.Model(&models.Node{}).Count(&total).Error; err != nil || total != 2 {
		t.Fatal("separate valid YAML node missing")
	}
}

// The actual Add Node handler must reject another client's transport syntax and
// invalid header values rather than partially importing them as valid HTTPS.
func TestNaiveStructuredImportRejectsAmbiguousTransportAndInvalidHeaders(t *testing.T) {
	setupClientsAPITestDB(t)
	for _, tc := range []struct{ name, input string }{
		{"stash-quic", "proxies:\n  - {name: ambiguous, type: naive, server: example.test, port: 443, quic: true}\n"},
		{"json-header-linebreak", `{"type":"naive","tag":"invalid-header","server":"example.test","server_port":443,"tls":{"enabled":true},"extra_headers":{"X-Foo":"one\r\nX-Other: two"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := decodeAPIResponse(t, performFormRequest(t, NodeAdd, map[string]string{"link": tc.input}))
			if res.Code == 200 {
				t.Fatal("invalid configuration unexpectedly imported")
			}
			var total int64
			if err := database.DB.Model(&models.Node{}).Count(&total).Error; err != nil || total != 0 {
				t.Fatal("failed import left a partially interpreted node")
			}
		})
	}
}

func TestNaiveStandaloneCLIImport(t *testing.T) {
	setupClientsAPITestDB(t)
	for _, tc := range []struct {
		name, input, host, transport string
		port                         int
	}{
		{"https", `{"listen":"socks://127.0.0.1:1080","proxy":"https://demo:p%40ss@cli-h2.example.test","insecure-concurrency":"2","idle-timeout":7,"extra-headers":"X-Label: one"}`, "cli-h2.example.test", "https", 443},
		{"quic-array", `{"listen":["socks://127.0.0.1:1080"],"proxy":["quic://demo:p%40ss@cli-quic.example.test:8443"],"insecure-concurrency":2,"idle-timeout":"7","extra-headers":"X-Label: one"}`, "cli-quic.example.test", "quic", 8443},
		{"multiple-hops", `{"listen":"socks://127.0.0.1:1080","proxy":"https://a.example.test,https://b.example.test"}`, "", "", 0},
		{"multiple-entries", `{"listen":"socks://127.0.0.1:1080","proxy":["https://a.example.test","https://b.example.test"]}`, "", "", 0},
		{"unknown-key", `{"listen":"socks://127.0.0.1:1080","proxy":"https://a.example.test","unknown-option":true}`, "", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var before, after int64
			if err := database.DB.Model(&models.Node{}).Count(&before).Error; err != nil {
				t.Fatal(err)
			}
			res := decodeAPIResponse(t, performFormRequest(t, NodeAdd, map[string]string{"link": tc.input}))
			if err := database.DB.Model(&models.Node{}).Count(&after).Error; err != nil {
				t.Fatal(err)
			}
			if tc.host == "" {
				if res.Code == 200 || before != after {
					t.Fatal("unrepresentable CLI config imported")
				}
				return
			}
			if res.Code != 200 || after != before+1 {
				t.Fatal("single-hop CLI config not imported")
			}
			var row models.Node
			if err := database.DB.Where("link_host = ?", tc.host).First(&row).Error; err != nil {
				t.Fatal(err)
			}
			proxy, err := protocol.LinkToProxy(protocol.Urls{Url: row.Link}, protocol.OutputConfig{})
			if err != nil || proxy.Type != "naive" || proxy.Protocol != tc.transport || proxy.Port.Int() != tc.port || proxy.Username != "demo" || proxy.Password != "p@ss" || proxy.NaiveOptions == nil || proxy.NaiveOptions.InsecureConcurrency != 2 || proxy.NaiveOptions.IdleTimeout != 7 || proxy.NaiveOptions.ExtraHeaders != "X-Label: one" {
				t.Fatal("original CLI transport/authentication/options changed on import")
			}
		})
	}
}

func TestNaiveMihomoSubscriptionRespectsKnownCoreVersion(t *testing.T) {
	setupClientsAPITestDB(t)
	sub, _ := createClientSubscriptionFixture(t, writeTestClashTemplate(t), "", "naive-version", "naive-version-token", "keep")
	n := models.Node{Name: "native", LinkName: "native", Link: "naive+https://example.test#native", Protocol: "naive", Source: "manual"}
	if err := n.Add(); err != nil {
		t.Fatal(err)
	}
	sub.Nodes = []models.Node{n}
	if err := sub.AddNode(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, ua, query string
		want            bool
	}{
		{"legacy", "Mihomo/1.19.35", "", false},
		{"current", "Mihomo/v1.19.36", "", true},
		{"unknown", "Example Client", "&client=mihomo", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/c/?token=naive-version-token"+tc.query, nil)
			c.Request.Header.Set("User-Agent", tc.ua)
			GetClient(c)
			if recorder.Code != http.StatusOK {
				t.Fatalf("subscription response status %d", recorder.Code)
			}
			var output struct {
				Proxies []protocol.Proxy `yaml:"proxies"`
				Groups  []struct {
					Name    string   `yaml:"name"`
					Proxies []string `yaml:"proxies"`
				} `yaml:"proxy-groups"`
			}
			if err := yaml.Unmarshal(recorder.Body.Bytes(), &output); err != nil {
				t.Fatal(err)
			}
			names := map[string]bool{}
			var naiveName string
			for _, p := range output.Proxies {
				names[p.Name] = true
				if p.Type == "naive" {
					naiveName = p.Name
				}
			}
			wantCount := 1
			if tc.want {
				wantCount++
			}
			if (naiveName != "") != tc.want || len(names) != wantCount {
				t.Fatal("known core version emitted wrong set of protocols")
			}
			if len(output.Groups) == 0 || len(output.Groups[0].Proxies) == 0 {
				t.Fatal("filtered subscription has no usable group")
			}
			for _, group := range output.Groups {
				for _, member := range group.Proxies {
					if !names[member] {
						t.Fatalf("group references missing node %s", member)
					}
				}
			}
			if tc.want && !slices.Contains(output.Groups[0].Proxies, naiveName) {
				t.Fatal("Naive missing from current-core group")
			}
		})
	}
}
