package protocol

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestNaiveShareLinksPreserveEndpointAndCredentials(t *testing.T) {
	for _, transport := range []struct {
		scheme string
		port   int
	}{{"https", 443}, {"quic", 443}, {"http", 80}} {
		t.Run(transport.scheme, func(t *testing.T) {
			const name = "分享 2# +"
			const username, password = "user@team", "p@: /%#?+"
			endpoint := "naive+" + transport.scheme + "://" + url.UserPassword(username, password).String() + "@[2001:db8::1]#" + url.PathEscape(name)
			proxy, err := LinkToProxy(Urls{Url: endpoint}, OutputConfig{})
			if err != nil {
				t.Fatalf("valid share rejected: %v", err)
			}
			if proxy.Type != "naive" || proxy.Name != name || strings.Trim(proxy.Server, "[]") != "2001:db8::1" || proxy.Port.Int() != transport.port || proxy.Username != username || proxy.Password != password {
				t.Fatal("proxy credentials, name, IPv6 endpoint or default port changed")
			}
			regenerated, err := EncodeProxyLink(proxy)
			if err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(regenerated)
			if err != nil || u.Hostname() != "2001:db8::1" || u.Scheme != "naive+"+transport.scheme || u.Fragment != name {
				t.Fatal("export changed the transport, IPv6 address or display name")
			}
			if pass, ok := u.User.Password(); !ok || pass != password || u.User.Username() != username {
				t.Fatal("password or username changed when exported")
			}
			renamed := RenameNodeLink(regenerated, "new name")
			after, err := LinkToProxy(Urls{Url: renamed}, OutputConfig{})
			if err != nil || after.Name != "new name" || GenerateProxyContentHash(proxy) != GenerateProxyContentHash(after) {
				t.Fatal("renaming changed the connection identity")
			}
		})
	}
	for _, existing := range []string{"http://test:pass@example.test:80#http", "https://test:pass@example.test:443#https"} {
		if GetProtocolFromLink(existing) == "naive" {
			t.Fatal("ordinary HTTP(S) link misclassified as Naive")
		}
	}
}

// Verify semantic preservation through storage and a full raw-editor form save.
func TestNaiveMihomoYAMLRawEditRoundTrip(t *testing.T) {
	const input = `name: first
type: naive
server: edge.example.test
port: 8443
username: test
password: fixture
protocol: quic
sni: front.example.test
insecure-concurrency: 2
idle-timeout: 5
tunnel-timeout: 30
extra-headers: "X-Fixture: 1"
udp: true
udp-over-tcp: true
udp-over-tcp-version: 2
`
	var first Proxy
	if err := yaml.Unmarshal([]byte(input), &first); err != nil {
		t.Fatal(err)
	}
	stored, err := EncodeProxyLink(first)
	if err != nil || stored == "" {
		t.Fatal("accepted Mihomo Naive node did not produce a storable link")
	}
	info, err := ParseNodeLink(stored)
	if err != nil || info.Protocol != "naive" {
		t.Fatal("stored node unreadable to the raw editor")
	}
	info.Fields["Name"] = "changed"
	fields, err := json.Marshal(info.Fields)
	if err != nil {
		t.Fatal(err)
	}
	edited, err := UpdateNodeLinkFields(stored, string(fields))
	if err != nil {
		t.Fatal(err)
	}
	after, err := LinkToProxy(Urls{Url: edited}, OutputConfig{Udp: true})
	if err != nil {
		t.Fatal(err)
	}
	b, err := yaml.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	var want, got map[string]any
	if err := yaml.Unmarshal([]byte(input), &want); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	want["name"] = "changed"
	for key, value := range want {
		if !reflect.DeepEqual(got[key], value) {
			t.Errorf("Mihomo option %s was lost or changed by raw-editor round trip", key)
		}
	}
}

func TestNaiveInvalidShareDoesNotExposeCredentials(t *testing.T) {
	const secret = "marker-password-only"
	for _, tc := range []struct{ name, authority string }{
		{"missing-host", ":443"}, {"zero-port", "edge.example.test:0"},
		{"oversize-port", "edge.example.test:65536"}, {"nonnumeric-port", "edge.example.test:not-a-port"},
		{"malformed-escape", "edge.example.test:443#%zz"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link := fmt.Sprintf("naive+https://user:%s@%s", secret, tc.authority)
			if _, err := ExtractLinkIdentity(link); err == nil || strings.Contains(err.Error(), secret) {
				t.Fatal("invalid input accepted or error contained credentials")
			}
		})
	}
}

// Native Mihomo accepts UDP routing and UDP-over-TCP as independent flags.
// Only the combination actually enables datagrams in the outbound.
func TestNaiveNativeUDPFlagsRemainIndependent(t *testing.T) {
	for _, transport := range []string{"http", "https", "quic"} {
		for _, flags := range []struct{ udp, uot bool }{{true, false}, {false, true}, {true, true}, {false, false}} {
			link := fmt.Sprintf("naive+%s://user:fixture@example.test:8443?udp=%t&udp-over-tcp=%t#node", transport, flags.udp, flags.uot)
			p, err := LinkToProxy(Urls{Url: link}, OutputConfig{Udp: true})
			if err != nil {
				t.Fatalf("%s udp=%t uot=%t rejected: %v", transport, flags.udp, flags.uot, err)
			}
			data, err := yaml.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				UDP bool `yaml:"udp"`
				UOT bool `yaml:"udp-over-tcp"`
			}
			if err := yaml.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if got.UDP != flags.udp || got.UOT != flags.uot {
				t.Fatalf("%s UDP flags coupled or changed: %+v", transport, got)
			}
		}
	}
}

func TestNaiveShareOnlyAcceptsInlineCACertificates(t *testing.T) {
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: fixture.Certificate().Raw}))
	for _, tc := range []struct {
		name, ca string
		valid    bool
	}{
		{"cert", cert, true},
		{"cert-bundle", cert + cert, true},
		{"mixed-key", cert + "-----BEGIN PRIVATE KEY-----\nZHVtbXk=\n-----END PRIVATE KEY-----\n", false},
		{"mixed-garbage", cert + "non-PEM data", false},
		{"malformed-prefix", "-----BEGIN CERTIFICATE-----\nZHVtbXk=\n" + cert, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link := "naive+https://example.test?ca=" + url.QueryEscape(tc.ca)
			p, err := LinkToProxy(Urls{Url: link}, OutputConfig{})
			if (err == nil) != tc.valid {
				t.Fatalf("unexpected CA import result (success=%v)", err == nil)
			}
			if tc.valid && p.Ca != tc.ca {
				t.Fatal("valid inline CA bundle changed")
			}
		})
	}
}

func TestNaiveHostMapPreservesTLSHostname(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mihomo.yaml")
	if err := os.WriteFile(path, []byte("proxies: []\nproxy-groups: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	links := []Urls{
		{Url: "naive+https://edge.example.test#implicit"},
		{Url: "naive+quic://edge.example.test?sni=front.example.test#explicit"},
		{Url: "naive+http://edge.example.test#plaintext"},
	}
	data, err := EncodeClash(links, OutputConfig{Clash: path, ClientTarget: "mihomo", ReplaceServerWithHost: true, HostMap: map[string]string{"edge.example.test": "192.0.2.11"}})
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Proxies []Proxy `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	expected := map[string]string{"implicit": "edge.example.test", "explicit": "front.example.test", "plaintext": ""}
	if len(config.Proxies) != len(expected) {
		t.Fatal("HostMap dropped a Naive node")
	}
	for _, p := range config.Proxies {
		if want, ok := expected[p.Name]; !ok || p.Sni != want || p.Server != "192.0.2.11" {
			t.Fatalf("HostMap changed the TLS identity for %s", p.Name)
		}
	}
}
