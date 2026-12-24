package protocol

import (
	"encoding/base64"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestSudokuOfficialShortLinkAndRawEdit(t *testing.T) {
	const payload = `{"n":"数独节点","h":"2001:db8::1","p":8443,"k":"example-key","a":"ascii","m":1081,"x":true,"hm":"ws","ht":true,"hh":"edge.example","hx":"auto","hy":"proxy"}`
	link := "SUDOKU://" + base64.URLEncoding.EncodeToString([]byte(payload))
	identity, err := ExtractLinkIdentity(link)
	if err != nil || identity.Protocol != "sudoku" || identity.Name != "数独节点" || identity.Address != "[2001:db8::1]:8443" {
		t.Fatalf("unexpected Sudoku identity: %+v, %v", identity, err)
	}
	parsed, err := ParseNodeLink(link)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Fields["CustomTables"] != "" || parsed.Fields["AEADMethod"] != "none" || parsed.Fields["TableType"] != "prefer_ascii" {
		t.Fatal("short-link defaults and editable fields were not resolved")
	}
	updated, err := UpdateNodeLinkFields(link, `{"Name":"renamed","PaddingMin":0,"CustomTables":"xpxvvpvv, vxpvxvvp"}`)
	if err != nil {
		t.Fatal(err)
	}
	target, err := DecodeSudokuURL(updated)
	if err != nil || target.Name != "renamed" || target.LocalPort != 1081 || target.PaddingMin != 0 || target.PaddingMax != 15 ||
		!target.PackedDownlink || !target.HTTPMaskTLS || target.HTTPMaskHost != "edge.example" || target.CustomTables != "xpxvvpvv, vxpvxvvp" {
		t.Fatalf("Sudoku edit lost node settings, decode error: %v", err)
	}
	if !SupportsClientForLink(updated, ClientClash) || !SupportsClientForLink(updated, ClientMihomo) ||
		SupportsClientForLink(updated, ClientV2ray) || SupportsClientForLink(updated, ClientSurge) {
		t.Fatal("unexpected Sudoku client support")
	}
}

func TestSudokuClashRoundTrip(t *testing.T) {
	const document = `
name: original
type: sudoku
server: 2001:db8::2
port: 443
key: example-key
padding-min: 0
padding-max: 0
table-type: up_entropy_down_ascii
custom-tables: [xpxvvpvv, vxpvxvvp]
enable-pure-downlink: false
multiplex: "off"
http-mask: false
http-mask-mode: poll
http-mask-multiplex: auto
path-root: legacy
httpmask:
  mode: ws
  tls: true
  host: front.example:443
  multiplex: "on"
mptcp: true
dialer-proxy: base
additional-field: keep
`
	var imported Proxy
	if err := yaml.Unmarshal([]byte(document), &imported); err != nil {
		t.Fatal(err)
	}
	link, err := EncodeProxyLink(imported)
	if err != nil {
		t.Fatal(err)
	}
	extra, err := EncodeClashExtra(imported)
	if err != nil || strings.TrimSpace(extra) != "additional-field: keep" {
		t.Fatalf("unexpected retained fields: %q, %v", extra, err)
	}
	rebuilt, err := LinkToProxy(Urls{Url: link, ClashExtra: extra}, OutputConfig{Udp: true})
	if err != nil {
		t.Fatal(err)
	}
	if GenerateProxyContentHash(imported) != GenerateProxyContentHash(rebuilt) {
		t.Fatal("Sudoku content hash changed during YAML round trip")
	}
	data, err := yaml.Marshal(rebuilt)
	if err != nil {
		t.Fatal(err)
	}
	var exported map[string]any
	if err := yaml.Unmarshal(data, &exported); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"name": "original", "type": "sudoku", "server": "2001:db8::2", "port": 443, "key": "example-key",
		"padding-min": 0, "padding-max": 0, "padding-rate": 0, "table-type": "up_entropy_down_ascii", "aead-method": "chacha20-poly1305",
		"custom-tables": []any{"xpxvvpvv", "vxpvxvvp"}, "enable-pure-downlink": false, "multiplex": "on",
		"httpmask": map[string]any{"mode": "ws", "tls": true, "host": "front.example:443", "path-root": "legacy"},
		"udp":      true, "mptcp": true, "dialer-proxy": "base", "additional-field": "keep",
	}
	if !reflect.DeepEqual(exported, want) {
		t.Fatalf("unexpected Sudoku export:\n%s", data)
	}
}

func TestSudokuRejectsInvalidLinks(t *testing.T) {
	for _, payload := range []string{
		`{"h":"example.org","p":443}`,
		`{"p":443,"k":"key"}`,
		`{"h":"example.org","p":65536,"k":"key"}`,
		`{"h":"example.org","p":443,"k":"key","padding-min":16}`,
		`{"h":"example.org","p":443,"k":"key","hm":"unknown"}`,
		`{"h":"example.org","p":443,"k":"key","a":"invalid"}`,
	} {
		if _, err := DecodeSudokuURL(sudokuURLPrefix + base64.RawURLEncoding.EncodeToString([]byte(payload))); err == nil {
			t.Fatalf("accepted invalid Sudoku payload %s", payload)
		}
	}
	if _, err := DecodeSudokuURL("sudoku://not+base64url"); err == nil {
		t.Fatal("accepted invalid Sudoku encoding")
	}
}

func TestSudokuClashFieldsDoNotCaptureOtherProtocolExtras(t *testing.T) {
	var proxy Proxy
	if err := yaml.Unmarshal([]byte("type: vless\nmultiplex: {enabled: true}\npath-root: custom\n"), &proxy); err != nil {
		t.Fatal(err)
	}
	extra, err := EncodeClashExtra(proxy)
	if err != nil || !strings.Contains(extra, "multiplex: {enabled: true}") || !strings.Contains(extra, "path-root: custom") {
		t.Fatalf("expected both unknown attributes, got %q, %v", extra, err)
	}
}

func TestSudokuPaddingMigration(t *testing.T) {
	const prefix = "name: example\ntype: sudoku\nserver: example.invalid\nport: 443\nkey: fixture-key\n"
	for _, tc := range []struct {
		name, fields string
		min, max     int
		rate         float64
		explicit     bool
	}{
		{"legacy defaults", "", 10, 30, .30, false},
		{"legacy closed", "padding-min: 0\npadding-max: 0", 0, 0, 0, false},
		{"legacy nonzero minimum", "padding-min: 7\npadding-max: 66", 7, 66, .66, false},
		{"legacy min only above default max", "padding-min: 65", 65, 65, .65, false},
		{"legacy max only below default min", "padding-max: 4", 4, 4, .04, false},
		{"native fractional", "padding-rate: 0.125", 0, 13, .125, true},
		{"native explicit zero", "padding-rate: 0", 0, 0, 0, true},
		{"native wins without changing legacy", "padding-min: 7\npadding-max: 66\npadding-rate: 0", 7, 66, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var p Proxy
			if err := yaml.Unmarshal([]byte(prefix+tc.fields), &p); err != nil {
				t.Fatal(err)
			}
			link, err := EncodeProxyLink(p)
			if err != nil {
				t.Fatal(err)
			}
			stored, err := DecodeSudokuURL(link)
			if err != nil {
				t.Fatal(err)
			}
			if stored.PaddingMin != tc.min || stored.PaddingMax != tc.max || (stored.PaddingRate != nil) != tc.explicit ||
				(stored.PaddingRate != nil && *stored.PaddingRate != tc.rate) {
				t.Fatalf("incorrect stored min=%d, max=%d, rate=%v", stored.PaddingMin, stored.PaddingMax, stored.PaddingRate)
			}
			rebuilt, err := LinkToProxy(Urls{Url: link}, OutputConfig{})
			if err != nil {
				t.Fatal(err)
			}
			b, err := yaml.Marshal(rebuilt)
			if err != nil {
				t.Fatal(err)
			}
			var reimported Proxy
			if err := yaml.Unmarshal(b, &reimported); err != nil {
				t.Fatal(err)
			}
			if GenerateProxyContentHash(rebuilt) != GenerateProxyContentHash(reimported) {
				t.Fatal("re-importing dual-version YAML changed the content hash")
			}
			var wire SudokuProxyOptions
			if err := yaml.Unmarshal(b, &wire); err != nil {
				t.Fatal(err)
			}
			if wire.PaddingRate == nil || *wire.PaddingRate != tc.rate || *wire.PaddingMin != tc.min || *wire.PaddingMax != tc.max {
				t.Fatalf("wrong kernel options:\n%s", b)
			}
			if !tc.explicit && rebuilt.SudokuOptions.PaddingRate != nil {
				t.Fatal("export rewrote original settings")
			}
		})
	}
	for _, rate := range []string{"-0.1", "1.1", ".nan"} {
		var p Proxy
		if err := yaml.Unmarshal([]byte(prefix+"padding-rate: "+rate), &p); err != nil {
			continue
		}
		if _, err := EncodeProxyLink(p); err == nil {
			t.Errorf("accepted out-of-range rate %s", rate)
		}
	}
}

func TestSudokuPaddingFromOldRetainedYAML(t *testing.T) {
	const legacy = "sudoku://eyJoIjoiZXhhbXBsZS5vcmciLCJwIjo0NDMsImsiOiJrZXkifQ"
	proxy, err := LinkToProxy(Urls{Url: legacy, ClashExtra: "padding-rate: 0\n"}, OutputConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if proxy.SudokuOptions.PaddingRate == nil || *proxy.SudokuOptions.PaddingRate != 0 {
		t.Fatal("lost explicit old padding-rate")
	}
	if err := ApplyClashExtra(&proxy, "padding-rate: 0.9"); err != nil || *proxy.SudokuOptions.PaddingRate != 0 {
		t.Fatal("retained field overrode explicit rate")
	}
	if _, err := LinkToProxy(Urls{Url: legacy, ClashExtra: "padding-rate: invalid\n"}, OutputConfig{}); err == nil {
		t.Fatal("silently accepted invalid saved rate")
	}
}
