package protocol

import (
	"bytes"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"sublink/internal/yamlutil"

	"golang.org/x/net/http/httpguts"
	"gopkg.in/yaml.v3"
)

const naiveScheme = "naive"

type naiveProtocol struct{ *ProxyProtocolSpec }

func init() {
	base := newProtocolSpec(naiveScheme, []string{"naive+https://", "naive+quic://", "naive+http://"}, "NaiveProxy", "#16697a", "N", Naive{}, "Name",
		DecodeNaiveURL, EncodeNaiveURL, func(n Naive) LinkIdentity {
			return buildIdentity(naiveScheme, n.Name, n.Server, strconv.Itoa(n.Port))
		},
		FieldMeta{Name: "Name", Label: "节点名称", Type: "string", Group: "basic"},
		FieldMeta{Name: "Server", Label: "服务器地址", Type: "string", Group: "basic"},
		FieldMeta{Name: "Port", Label: "端口", Type: "int", Group: "basic"},
		FieldMeta{Name: "Username", Label: "用户名", Type: "string", Group: "auth"},
		FieldMeta{Name: "Password", Label: "密码", Type: "string", Group: "auth", Secret: true},
		FieldMeta{Name: "Protocol", Label: "传输协议", Type: "string", Group: "transport", Options: []string{"https", "quic", "http"}, Description: "http 不提供 TLS 加密；Mihomo >= v1.19.36"},
		FieldMeta{Name: "UDP", Label: "允许 UDP", Type: "bool", Group: "transport", Description: "需同时开启 UDP over TCP，且服务端支持对应版本"},
		FieldMeta{Name: "UDPOverTCP", Label: "UDP over TCP", Type: "bool", Group: "transport"},
		FieldMeta{Name: "UDPOverTCPVersion", Label: "UoT 版本", Type: "int", Group: "transport", Options: []string{"0", "1", "2"}, Description: "0 使用 Mihomo 默认版本 1"},
		FieldMeta{Name: "SNI", Label: "SNI", Type: "string", Group: "tls"},
		FieldMeta{Name: "CA", Label: "CA 证书（PEM）", Type: "string", Group: "tls", Multiline: true, Advanced: true},
		FieldMeta{Name: "ECHOpts", Label: "ECH 选项（JSON）", Type: "string", Group: "tls", Multiline: true, Advanced: true, Placeholder: `{"enable":true}`},
		FieldMeta{Name: "InsecureConcurrency", Label: "并发连接数", Type: "int", Group: "advanced", Advanced: true},
		FieldMeta{Name: "IdleTimeout", Label: "空闲超时（秒）", Type: "int", Group: "advanced", Advanced: true},
		FieldMeta{Name: "TunnelTimeout", Label: "隧道超时（秒）", Type: "int", Group: "advanced", Advanced: true},
		FieldMeta{Name: "ExtraHeaders", Label: "额外请求头（每行一个）", Type: "string", Group: "advanced", Multiline: true, Advanced: true, Secret: true},
		FieldMeta{Name: "TFO", Label: "TCP Fast Open", Type: "bool", Group: "advanced", Advanced: true},
		FieldMeta{Name: "MPTCP", Label: "MPTCP", Type: "bool", Group: "advanced", Advanced: true},
		FieldMeta{Name: "InterfaceName", Label: "本地网卡", Type: "string", Group: "advanced", Advanced: true},
		FieldMeta{Name: "RoutingMark", Label: "路由标记", Type: "int", Group: "advanced", Advanced: true},
		FieldMeta{Name: "IPVersion", Label: "IP 版本偏好", Type: "string", Group: "advanced", Advanced: true, Options: []string{"dual", "ipv4", "ipv6", "ipv4-prefer", "ipv6-prefer"}},
		FieldMeta{Name: "DialerProxy", Label: "前置代理", Type: "string", Group: "advanced", Advanced: true},
	).WithClientSupport(ClientMihomo)
	base.encode = func(v any) (string, error) {
		n, ok := v.(Naive)
		if !ok {
			return "", errors.New("invalid Naive node")
		}
		return encodeNaiveLink(n)
	}
	spec := newProxyProtocolSpec(base, buildNaiveProxy, func(p Proxy) bool {
		return proxyTypeMatches(p, naiveScheme)
	}, ConvertProxyToNaive, EncodeNaiveURL)
	spec.fromProxy = func(p Proxy) (string, error) {
		n, err := naiveFromProxy(p)
		if err != nil {
			return "", err
		}
		return encodeNaiveLink(n)
	}
	MustRegisterProtocol(naiveProtocol{spec})
}

// Naive stores a single endpoint. The scheme explicitly distinguishes Naive
// from an ordinary HTTP(S) CONNECT proxy, which cannot negotiate its padding.
type Naive struct {
	Name                string
	Server              string
	Port                int
	Username            string
	Password            string
	Protocol            string
	SNI                 string
	CA                  string
	ECHOpts             string
	InsecureConcurrency int
	IdleTimeout         int
	TunnelTimeout       int
	ExtraHeaders        string
	UDP                 bool
	UDPOverTCP          bool
	UDPOverTCPVersion   int
	TFO                 bool
	MPTCP               bool
	InterfaceName       string
	RoutingMark         int
	IPVersion           string
	DialerProxy         string
}

type NaiveProxyOptions struct {
	InsecureConcurrency int    `yaml:"insecure-concurrency,omitempty"`
	IdleTimeout         int    `yaml:"idle-timeout,omitempty"`
	TunnelTimeout       int    `yaml:"tunnel-timeout,omitempty"`
	ExtraHeaders        string `yaml:"extra-headers,omitempty"`
	UDPOverTCP          bool   `yaml:"udp-over-tcp,omitempty"`
	UDPOverTCPVersion   int    `yaml:"udp-over-tcp-version,omitempty"`
}

var naiveYAMLFields = yamlFieldNames(reflect.TypeFor[NaiveProxyOptions]())

func (naiveProtocol) decodeProxyYAML(value *yaml.Node, proxy *Proxy) error {
	var options NaiveProxyOptions
	if err := yamlutil.DecodeWithStringBools(value, &options); err != nil {
		return errors.New("invalid Naive YAML options")
	}
	if mapping := yamlMappingNode(value); mapping != nil {
		for i := 0; i+1 < len(mapping.Content); i += 2 {
			if mapping.Content[i].Value == "tls" {
				var tls bool
				if err := mapping.Content[i+1].Decode(&tls); err != nil || tls == strings.EqualFold(proxy.Protocol, "http") {
					return errors.New("Naive TLS flag conflicts with protocol")
				}
			}
		}
	}
	proxy.NaiveOptions = &options
	return nil
}

func (naiveProtocol) encodeProxyYAML(p Proxy) any {
	return struct {
		proxyYAML          `yaml:",inline"`
		*NaiveProxyOptions `yaml:",inline"`
	}{proxyYAML(p), p.NaiveOptions}
}
func (naiveProtocol) proxyYAMLFieldNames() map[string]struct{} { return naiveYAMLFields }

func (naiveProtocol) stableIdentityFields() []string {
	// Match password rotations only when the endpoint, account and transport
	// are unique within the same subscription snapshot.
	return []string{"Server", "Port", "Username", "Protocol", "SNI"}
}
func (naiveProtocol) normalizeProxyForHash(p Proxy) Proxy {
	n, err := naiveFromProxy(p)
	if err != nil || n.normalize() != nil {
		return p
	}
	if n.UDPOverTCPVersion == 1 {
		n.UDPOverTCPVersion = 0
	}
	if n.SNI == n.Server {
		n.SNI = ""
	}
	normalized := n.toProxy()
	normalized.ClashExtra = p.ClashExtra
	return normalized
}

func DecodeNaiveURL(link string) (Naive, error) {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil || u.Opaque != "" || (u.Path != "" && u.Path != "/") {
		return Naive{}, errors.New("invalid Naive URL")
	}
	transport := strings.TrimPrefix(strings.ToLower(u.Scheme), "naive+")
	if !strings.HasPrefix(strings.ToLower(u.Scheme), "naive+") {
		return Naive{}, errors.New("invalid Naive URL scheme")
	}
	n := Naive{Name: u.Fragment, Server: u.Hostname(), Protocol: transport}
	if u.Port() != "" {
		n.Port, err = strconv.Atoi(u.Port())
		if err != nil || n.Port == 0 {
			return Naive{}, errors.New("invalid Naive port")
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return Naive{}, errors.New("invalid Naive port")
	}
	if u.User != nil {
		password, ok := u.User.Password()
		if !ok || u.User.Username() == "" || password == "" {
			return Naive{}, errors.New("invalid Naive authentication")
		}
		n.Username, n.Password = u.User.Username(), password
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return Naive{}, errors.New("invalid Naive query")
	}
	strFields := map[string]*string{"sni": &n.SNI, "ca": &n.CA, "ech-opts": &n.ECHOpts, "extra-headers": &n.ExtraHeaders, "interface-name": &n.InterfaceName, "ip-version": &n.IPVersion, "dialer-proxy": &n.DialerProxy}
	intFields := map[string]*int{"insecure-concurrency": &n.InsecureConcurrency, "idle-timeout": &n.IdleTimeout, "tunnel-timeout": &n.TunnelTimeout, "udp-over-tcp-version": &n.UDPOverTCPVersion, "routing-mark": &n.RoutingMark}
	boolFields := map[string]*bool{"udp": &n.UDP, "udp-over-tcp": &n.UDPOverTCP, "tfo": &n.TFO, "mptcp": &n.MPTCP}
	for key, values := range q {
		if len(values) != 1 {
			return Naive{}, errors.New("duplicate Naive query parameter")
		}
		v := values[0]
		if dest := strFields[key]; dest != nil {
			*dest = v
		} else if dest := intFields[key]; dest != nil {
			num, err := strconv.Atoi(v)
			if err != nil {
				return Naive{}, errors.New("invalid Naive integer option")
			}
			*dest = num
		} else if dest := boolFields[key]; dest != nil {
			flag, err := strconv.ParseBool(v)
			if err != nil {
				return Naive{}, errors.New("invalid Naive boolean option")
			}
			*dest = flag
		} else {
			return Naive{}, errors.New("unsupported Naive query parameter")
		}
	}
	if err := n.normalize(); err != nil {
		return Naive{}, err
	}
	return n, nil
}

func validNaiveHost(s string) bool {
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.Zone() == ""
	}
	if s == "" || len(s) > 254 {
		return false
	}
	for _, r := range s {
		allowed := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.'
		if !allowed {
			return false
		}
	}
	return true
}

func safeNaiveText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

type naiveECHOptions struct {
	Enable          bool   `json:"enable" yaml:"enable"`
	Config          string `json:"config,omitempty" yaml:"config,omitempty"`
	QueryServerName string `json:"query-server-name,omitempty" yaml:"query-server-name,omitempty"`
}

func parseNaiveECH(raw string) (naiveECHOptions, error) {
	var opts naiveECHOptions
	if strings.TrimSpace(raw) == "" {
		return opts, nil
	}
	if !strings.HasPrefix(strings.TrimSpace(raw), "{") {
		return opts, errors.New("invalid Naive ECH options")
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&opts); err != nil || !json.Valid([]byte(raw)) {
		return opts, errors.New("invalid Naive ECH options")
	}
	if opts.Config != "" {
		if _, err := base64.StdEncoding.DecodeString(opts.Config); err != nil {
			return opts, errors.New("invalid Naive ECH config")
		}
	}
	if opts.QueryServerName != "" && !validNaiveHost(opts.QueryServerName) {
		return opts, errors.New("invalid Naive ECH DNS name")
	}
	return opts, nil
}

// A CA bundle is public certificate material, never a path or a mixed
// cert/private-key export. Canonical PEM also makes hashes stable.
func normalizeNaiveCA(raw string) (string, error) {
	var bundle bytes.Buffer
	rest := bytes.TrimSpace([]byte(raw))
	for len(rest) > 0 {
		if !bytes.HasPrefix(rest, []byte("-----BEGIN CERTIFICATE-----")) {
			return "", errors.New("Naive CA must contain only inline PEM certificates")
		}
		const end = "-----END CERTIFICATE-----"
		pos := bytes.Index(rest, []byte(end))
		if pos < 0 {
			return "", errors.New("invalid Naive CA certificate")
		}
		length := pos + len(end)
		if bytes.Contains(rest[len("-----BEGIN CERTIFICATE-----"):length], []byte("-----BEGIN ")) {
			return "", errors.New("invalid Naive CA certificate")
		}
		block, left := pem.Decode(rest[:length])
		if len(bytes.TrimSpace(left)) != 0 || block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return "", errors.New("invalid Naive CA certificate")
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return "", errors.New("invalid Naive CA certificate")
		}
		if err := pem.Encode(&bundle, block); err != nil {
			return "", errors.New("invalid Naive CA certificate")
		}
		rest = bytes.TrimSpace(rest[length:])
	}
	if bundle.Len() == 0 {
		return "", errors.New("empty Naive CA bundle")
	}
	return bundle.String(), nil
}

func (n *Naive) normalize() error {
	n.Server = strings.Trim(strings.TrimSpace(n.Server), "[]")
	n.Protocol = strings.ToLower(strings.TrimSpace(n.Protocol))
	if n.Protocol == "" {
		n.Protocol = "https"
	}
	switch n.Protocol {
	case "http", "https", "quic":
	default:
		return errors.New("unsupported Naive transport")
	}
	if n.Port == 0 {
		n.Port = 443
		if n.Protocol == "http" {
			n.Port = 80
		}
	}
	if !validNaiveHost(n.Server) || n.Port < 1 || n.Port > 65535 {
		return errors.New("invalid Naive server or port")
	}
	if ip, err := netip.ParseAddr(n.Server); err == nil {
		n.Server = ip.String()
	} else {
		n.Server = strings.ToLower(n.Server)
	}
	if n.Name == "" {
		n.Name = net.JoinHostPort(n.Server, strconv.Itoa(n.Port))
	}
	if !safeNaiveText(n.Name) || !safeNaiveText(n.Username) || !safeNaiveText(n.Password) ||
		(n.Username == "") != (n.Password == "") || strings.Contains(n.Username, ":") {
		return errors.New("invalid Naive name or authentication")
	}
	if n.SNI != "" && !validNaiveHost(n.SNI) {
		return errors.New("invalid Naive SNI")
	}
	if n.CA != "" {
		ca, err := normalizeNaiveCA(n.CA)
		if err != nil {
			return err
		}
		n.CA = ca
	}
	ech, err := parseNaiveECH(n.ECHOpts)
	if err != nil {
		return err
	}
	if n.Protocol == "http" && (n.CA != "" || ech.Enable || n.SNI != "") {
		return errors.New("Naive HTTP cannot use TLS options")
	}
	if strings.TrimSpace(n.ECHOpts) != "" {
		data, _ := json.Marshal(ech)
		n.ECHOpts = string(data)
	}
	for _, v := range []int{n.InsecureConcurrency, n.IdleTimeout, n.TunnelTimeout, n.RoutingMark} {
		if v < 0 || v > math.MaxInt32 {
			return errors.New("invalid Naive integer option")
		}
	}
	if n.UDPOverTCPVersion < 0 || n.UDPOverTCPVersion > 2 {
		return errors.New("unsupported Naive UDP-over-TCP version")
	}
	switch n.IPVersion {
	case "", "dual", "ipv4", "ipv6", "ipv4-prefer", "ipv6-prefer":
	default:
		return errors.New("invalid Naive IP version")
	}
	if !safeNaiveText(n.InterfaceName) || !safeNaiveText(n.DialerProxy) {
		return errors.New("invalid Naive dialer options")
	}
	// Normalize editor line endings to the CRLF format the native client expects.
	headers := strings.ReplaceAll(n.ExtraHeaders, "\r\n", "\n")
	headers = strings.TrimRight(headers, "\n")
	if headers != "" {
		seen := map[string]bool{}
		for _, line := range strings.Split(headers, "\n") {
			name, value, ok := strings.Cut(line, ":")
			lower := strings.ToLower(name)
			if !ok || !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) ||
				strings.ContainsAny(value, "\r\n\x00") || seen[lower] {
				return errors.New("invalid or duplicate Naive extra header")
			}
			switch lower {
			case "host", "proxy-authorization", "padding", "content-length", "transfer-encoding", "connection", "proxy-connection", "upgrade":
				return errors.New("Naive extra header conflicts with transport-managed header")
			}
			seen[lower] = true
		}
	}
	n.ExtraHeaders = strings.ReplaceAll(headers, "\n", "\r\n")
	return nil
}

func EncodeNaiveURL(n Naive) string { link, _ := encodeNaiveLink(n); return link }
func encodeNaiveLink(n Naive) (string, error) {
	if err := n.normalize(); err != nil {
		return "", err
	}
	q := url.Values{}
	for k, v := range map[string]string{"sni": n.SNI, "ca": n.CA, "ech-opts": n.ECHOpts, "extra-headers": n.ExtraHeaders, "interface-name": n.InterfaceName, "ip-version": n.IPVersion, "dialer-proxy": n.DialerProxy} {
		if v != "" {
			q.Set(k, v)
		}
	}
	for k, v := range map[string]int{"insecure-concurrency": n.InsecureConcurrency, "idle-timeout": n.IdleTimeout, "tunnel-timeout": n.TunnelTimeout, "udp-over-tcp-version": n.UDPOverTCPVersion, "routing-mark": n.RoutingMark} {
		if v != 0 {
			q.Set(k, strconv.Itoa(v))
		}
	}
	for k, v := range map[string]bool{"udp": n.UDP, "udp-over-tcp": n.UDPOverTCP, "tfo": n.TFO, "mptcp": n.MPTCP} {
		if v {
			q.Set(k, "true")
		}
	}
	u := url.URL{Scheme: "naive+" + n.Protocol, Host: net.JoinHostPort(n.Server, strconv.Itoa(n.Port)), RawQuery: q.Encode(), Fragment: n.Name}
	if n.Username != "" {
		u.User = url.UserPassword(n.Username, n.Password)
	}
	return u.String(), nil
}

func naiveFromProxy(p Proxy) (Naive, error) {
	n := ConvertProxyToNaive(p)
	if p.Port.Int() <= 0 {
		return n, errors.New("Naive YAML requires a valid port")
	}
	if p.Skip_cert_verify || p.Client_fingerprint != "" || p.Fingerprint != "" || p.Servername != "" || len(p.Alpn) > 0 || len(p.Reality_opts) > 0 || p.Disable_sni || p.Congestion_controller != "" {
		return n, errors.New("unsupported Naive TLS option; use sni and inline ca")
	}
	// These are defined by other clients, not the native Mihomo Naive
	// outbound. Treat them as unsupported input rather than silently using
	// HTTPS (for example a Stash quic:true node) or losing a TLS pin.
	if extra := yamlMappingNode(&p.ClashExtra); extra != nil {
		for j := 0; j+1 < len(extra.Content); j += 2 {
			switch extra.Content[j].Value {
			case "quic", "server-cert-fingerprint", "certificate_path", "certificate-path", "congestion-controller", "ecn":
				return n, errors.New("unsupported Naive transport or TLS option")
			}
		}
	}
	if len(p.ECH_opts) != 0 {
		b, err := json.Marshal(p.ECH_opts)
		if err != nil {
			return n, errors.New("invalid Naive ECH options")
		}
		n.ECHOpts = string(b)
	}
	return n, nil
}

func ConvertProxyToNaive(p Proxy) Naive {
	options := p.NaiveOptions
	if options == nil {
		options = &NaiveProxyOptions{}
	}
	return Naive{Name: p.Name, Server: p.Server, Port: p.Port.Int(), Username: p.Username, Password: p.Password,
		Protocol: p.Protocol, SNI: p.Sni, CA: p.Ca, InsecureConcurrency: options.InsecureConcurrency, IdleTimeout: options.IdleTimeout,
		TunnelTimeout: options.TunnelTimeout, ExtraHeaders: options.ExtraHeaders, UDP: p.Udp, UDPOverTCP: options.UDPOverTCP,
		UDPOverTCPVersion: options.UDPOverTCPVersion, TFO: p.Tfo, MPTCP: p.Mptcp, InterfaceName: p.Interface_name,
		RoutingMark: p.Routing_mark, IPVersion: p.Ip_version, DialerProxy: p.Dialer_proxy}
}

func (n Naive) toProxy() Proxy {
	var ech map[string]any
	if n.ECHOpts != "" {
		_ = json.Unmarshal([]byte(n.ECHOpts), &ech)
	}
	return Proxy{Name: n.Name, Type: naiveScheme, Server: n.Server, Port: FlexPort(n.Port), Username: n.Username, Password: n.Password,
		Protocol: n.Protocol, Sni: n.SNI, Ca: n.CA, ECH_opts: ech, Udp: n.UDP, Tfo: n.TFO, Mptcp: n.MPTCP, Interface_name: n.InterfaceName,
		Routing_mark: n.RoutingMark, Ip_version: n.IPVersion, Dialer_proxy: n.DialerProxy, NaiveOptions: &NaiveProxyOptions{
			InsecureConcurrency: n.InsecureConcurrency, IdleTimeout: n.IdleTimeout, TunnelTimeout: n.TunnelTimeout, ExtraHeaders: n.ExtraHeaders,
			UDPOverTCP: n.UDPOverTCP, UDPOverTCPVersion: n.UDPOverTCPVersion}}
}

func buildNaiveProxy(link Urls, _ OutputConfig) (Proxy, error) {
	n, err := DecodeNaiveURL(link.Url)
	if err != nil {
		return Proxy{}, err
	}
	if link.DialerProxyName != "" {
		n.DialerProxy = link.DialerProxyName
	}
	return n.toProxy(), nil
}

// Naive's unmodeled extensions must reach the compatibility check rather
// than silently disappear before a sidecar conversion.
func (naiveProtocol) preserveClashBridgeExtra() bool { return true }

func (naiveProtocol) replaceProxyServer(p Proxy, address string) Proxy {
	if !strings.EqualFold(p.Protocol, "http") && p.Sni == "" {
		p.Sni = p.Server
	}
	p.Server = address
	return p
}

// Existing bridge output is called only for compatible clients. A sing-box
// sidecar cannot faithfully translate HTTP, ECH DNS overrides, Mihomo-only
// timeout/IP preferences, or other unsupported transport fields.
func (naiveProtocol) supportsClashBridgeClient(p Proxy, config OutputConfig) bool {
	client := config.ClientTarget
	switch client {
	case ClientMihomo:
		return !legacyNaiveMihomoUA(config.ClientUserAgent)
	case "", "clashmeta", "clash-meta", "json":
		return true
	case "singbox", "sing-box", "stash":
		n, err := naiveFromProxy(p)
		if err != nil || n.normalize() != nil || n.Protocol == "http" || n.UDP != n.UDPOverTCP ||
			n.IdleTimeout != 0 || n.TunnelTimeout != 0 || n.TFO || n.MPTCP ||
			n.InterfaceName != "" || n.RoutingMark != 0 || n.IPVersion != "" {
			return false
		}
		// An unknown retained extension cannot be guaranteed to have the same
		// meaning in a different client's config.
		if len(p.ClashExtra.Content) != 0 {
			return false
		}
		ech, _ := parseNaiveECH(n.ECHOpts)
		if ech.QueryServerName != "" {
			return false
		}
		if client == "stash" && (n.CA != "" || n.InsecureConcurrency != 0 || ech.Config != "") {
			return false
		}
		return true
	}
	return false
}

// Only clear, stable release versions identify a known older core. A custom,
// versionless or prerelease UA by itself does not establish compatibility.
func legacyNaiveMihomoUA(userAgent string) bool {
	for _, token := range strings.FieldsFunc(strings.ToLower(userAgent), func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("();,", r)
	}) {
		if version, ok := strings.CutPrefix(token, "mihomo/"); ok {
			parts := strings.Split(strings.TrimPrefix(version, "v"), ".")
			if len(parts) != 3 {
				continue
			}
			var numbers [3]int
			valid := true
			for i, part := range parts {
				n, err := strconv.Atoi(part)
				if err != nil || n < 0 || strconv.Itoa(n) != part {
					valid = false
					break
				}
				numbers[i] = n
			}
			if valid {
				return slices.Compare(numbers[:], []int{1, 19, 36}) < 0
			}
		}
	}
	return false
}

// Use Mihomo's actual default when the destination speaks a different default UoT version.
func (naiveProtocol) prepareClashBridgeProxy(p Proxy, client string) Proxy {
	switch client {
	case "sing-box", "singbox", "stash":
		if p.NaiveOptions != nil && p.NaiveOptions.UDPOverTCP && p.NaiveOptions.UDPOverTCPVersion == 0 {
			options := *p.NaiveOptions
			options.UDPOverTCPVersion = 1
			p.NaiveOptions = &options
		}
	}
	return p
}

// Compile-time assertion for all required protocol-owned capabilities.
var _ proxyYAMLCodec = naiveProtocol{}

// Preserve the canonical text of parsed JSON while rejecting trailing values.
func decodeNaiveJSON(data []byte, dest any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dest); err != nil || !json.Valid(data) {
		return fmt.Errorf("invalid Naive JSON options")
	}
	return nil
}

// sing-box 1.13+ explicitly represents Naive as a TLS outbound. Only import
// documented fields whose meanings can be carried into Mihomo.
type singBoxNaiveOutbound struct {
	Type                string                     `json:"type"`
	Tag                 string                     `json:"tag"`
	Server              string                     `json:"server"`
	ServerPort          int                        `json:"server_port"`
	Username            string                     `json:"username"`
	Password            string                     `json:"password"`
	QUIC                bool                       `json:"quic"`
	InsecureConcurrency int                        `json:"insecure_concurrency"`
	ExtraHeaders        map[string]json.RawMessage `json:"extra_headers"`
	UDPOverTCP          json.RawMessage            `json:"udp_over_tcp"`
	Detour              string                     `json:"detour"`
	TLS                 struct {
		Enabled         bool            `json:"enabled"`
		ServerName      string          `json:"server_name"`
		Insecure        bool            `json:"insecure"`
		Certificate     json.RawMessage `json:"certificate"`
		CertificatePath string          `json:"certificate_path"`
		ECH             struct {
			Enabled bool            `json:"enabled"`
			Config  json.RawMessage `json:"config"`
		} `json:"ech"`
	} `json:"tls"`
}

func stringOrList(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []string{s}, nil
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return list, nil
	}
	return nil, errors.New("invalid Naive JSON string/list")
}

func (naiveProtocol) decodeOutboundJSON(raw json.RawMessage) (Proxy, error) {
	var in singBoxNaiveOutbound
	if err := decodeNaiveJSON(raw, &in); err != nil {
		return Proxy{}, err
	}
	if !strings.EqualFold(in.Type, naiveScheme) || !in.TLS.Enabled || in.TLS.Insecure || in.TLS.CertificatePath != "" || in.ServerPort <= 0 {
		return Proxy{}, errors.New("unsupported Naive JSON TLS or server settings")
	}
	n := Naive{Name: in.Tag, Server: in.Server, Port: in.ServerPort, Username: in.Username, Password: in.Password,
		Protocol: "https", SNI: in.TLS.ServerName, InsecureConcurrency: in.InsecureConcurrency, DialerProxy: in.Detour}
	if in.QUIC {
		n.Protocol = "quic"
	}
	certs, err := stringOrList(in.TLS.Certificate)
	if err != nil {
		return Proxy{}, err
	}
	n.CA = strings.Join(certs, "\n")
	if len(in.ExtraHeaders) > 0 {
		keys := make([]string, 0, len(in.ExtraHeaders))
		for key := range in.ExtraHeaders {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		headers := make([]string, 0, len(keys))
		for _, name := range keys {
			values, err := stringOrList(in.ExtraHeaders[name])
			if err != nil || len(values) != 1 {
				return Proxy{}, errors.New("Naive JSON requires exactly one value per extra header")
			}
			if !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(values[0]) || strings.ContainsAny(values[0], "\r\n\x00") {
				return Proxy{}, errors.New("invalid Naive JSON extra header")
			}
			headers = append(headers, name+": "+values[0])
		}
		n.ExtraHeaders = strings.Join(headers, "\r\n")
	}
	if len(in.UDPOverTCP) > 0 && !bytes.Equal(in.UDPOverTCP, []byte("null")) {
		var enabled bool
		var ver int
		if json.Unmarshal(in.UDPOverTCP, &enabled) != nil {
			var uot struct {
				Enabled bool `json:"enabled"`
				Version int  `json:"version"`
			}
			if err := decodeNaiveJSON(in.UDPOverTCP, &uot); err != nil {
				return Proxy{}, err
			}
			enabled, ver = uot.Enabled, uot.Version
		}
		if enabled && ver == 0 {
			ver = 2
		} // sing-box's default differs from Mihomo.
		n.UDP, n.UDPOverTCP, n.UDPOverTCPVersion = enabled, enabled, ver
	}
	if in.TLS.ECH.Enabled || len(in.TLS.ECH.Config) > 0 {
		opts := naiveECHOptions{Enable: in.TLS.ECH.Enabled}
		cfg, err := stringOrList(in.TLS.ECH.Config)
		if err != nil {
			return Proxy{}, err
		}
		if len(cfg) > 0 {
			// sing-box expects ECH CONFIGS in PEM form; Mihomo expects its
			// decoded bytes as Base64.
			text := strings.Join(cfg, "\n")
			block, rest := pem.Decode([]byte(text))
			if block == nil || block.Type != "ECH CONFIGS" || len(bytes.TrimSpace(rest)) != 0 {
				return Proxy{}, errors.New("Naive JSON ECH config must be inline ECH CONFIGS PEM")
			}
			opts.Config = base64.StdEncoding.EncodeToString(block.Bytes)
		}
		data, _ := json.Marshal(opts)
		n.ECHOpts = string(data)
	}
	if err := n.normalize(); err != nil {
		return Proxy{}, err
	}
	return n.toProxy(), nil
}

// Import a single server from the original Naive CLI JSON. A local listen
// URI identifies the explicit config format but is not part of the node.
// Multi-hop and unmapped connection options cannot be represented here.
func (naiveProtocol) decodeStandaloneJSON(raw json.RawMessage) (Proxy, bool, error) {
	var shape map[string]json.RawMessage
	if json.Unmarshal(raw, &shape) != nil || len(shape["listen"]) == 0 || len(shape["proxy"]) == 0 || len(shape["type"]) != 0 {
		return Proxy{}, false, nil
	}
	var in struct {
		Listen              json.RawMessage `json:"listen"`
		Proxy               json.RawMessage `json:"proxy"`
		InsecureConcurrency json.RawMessage `json:"insecure-concurrency"`
		IdleTimeout         json.RawMessage `json:"idle-timeout"`
		TunnelTimeout       json.RawMessage `json:"tunnel-timeout"`
		ExtraHeaders        string          `json:"extra-headers"`
	}
	if err := decodeNaiveJSON(raw, &in); err != nil {
		return Proxy{}, true, err
	}
	listeners, listenErr := stringOrList(in.Listen)
	servers, serverErr := stringOrList(in.Proxy)
	if listenErr != nil || serverErr != nil || len(listeners) != 1 || len(servers) != 1 {
		return Proxy{}, true, errors.New("Naive JSON requires one listener and one proxy")
	}
	listener, err := url.Parse(listeners[0])
	if err != nil || listener.Host == "" || (listener.Scheme != "socks" && listener.Scheme != "http" && listener.Scheme != "redir") {
		return Proxy{}, true, errors.New("invalid Naive CLI listener")
	}
	server, err := url.Parse(servers[0])
	if err != nil || strings.Contains(servers[0], ",") || server.RawQuery != "" || server.ForceQuery || server.Fragment != "" || strings.Contains(servers[0], "#") ||
		(server.Scheme != "http" && server.Scheme != "https" && server.Scheme != "quic") {
		return Proxy{}, true, errors.New("Naive CLI requires a single supported proxy endpoint")
	}
	n, err := DecodeNaiveURL("naive+" + servers[0])
	if err != nil {
		return Proxy{}, true, err
	}
	for _, field := range []struct {
		raw  json.RawMessage
		dest *int
	}{
		{in.InsecureConcurrency, &n.InsecureConcurrency}, {in.IdleTimeout, &n.IdleTimeout}, {in.TunnelTimeout, &n.TunnelTimeout},
	} {
		if len(field.raw) == 0 {
			continue
		}
		if err := json.Unmarshal(field.raw, field.dest); err != nil {
			var text string
			if json.Unmarshal(field.raw, &text) != nil {
				return Proxy{}, true, errors.New("invalid Naive CLI integer option")
			}
			value, err := strconv.Atoi(text)
			if err != nil {
				return Proxy{}, true, errors.New("invalid Naive CLI integer option")
			}
			*field.dest = value
		}
		if *field.dest < 1 {
			return Proxy{}, true, errors.New("invalid Naive CLI integer option")
		}
	}
	n.ExtraHeaders = in.ExtraHeaders
	if err := n.normalize(); err != nil {
		return Proxy{}, true, err
	}
	return n.toProxy(), true, nil
}
