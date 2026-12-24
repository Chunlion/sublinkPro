package mihomo

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sublink/internal/testutil"
	"sublink/node/protocol"

	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/listener/inbound"
	"gopkg.in/yaml.v3"
)

var naiveTestBody = strings.Repeat("NaiveProxy fixture body\n", 1024)

type naiveCheckTunnel struct {
	mockTunnel
	delivered atomic.Int32
}

// Terminate the HTTP request inside the authenticated tunnel; never dial its destination.
func (t *naiveCheckTunnel) HandleTCPConn(conn net.Conn, metadata *C.Metadata) {
	defer func() { _ = conn.Close() }()
	if metadata.Type != C.NAIVE || metadata.InUser != "user" {
		return
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	req, err := http.ReadRequest(bufio.NewReader(conn))
	if err != nil {
		return
	}
	defer func() { _ = req.Body.Close() }()
	if req.Host != "192.0.2.17" || req.URL.Path != "/fixture" {
		return
	}
	t.delivered.Add(1)
	_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: %d\r\n\r\n", len(naiveTestBody))
	if req.Method != http.MethodHead {
		_, _ = io.WriteString(conn, naiveTestBody)
	}
}

// Echo only the test destination inside the local fixture. No UDP packets
// are forwarded to a network, even if the client supplies another target.
func (t *naiveCheckTunnel) HandleUDPPacket(packet C.UDPPacket, metadata *C.Metadata) {
	defer packet.Drop()
	if metadata.Type == C.NAIVE && metadata.NetWork == C.UDP && metadata.InUser == "user" &&
		metadata.DstIP == netip.MustParseAddr("192.0.2.17") && metadata.DstPort == 5353 {
		_, _ = packet.WriteBack(packet.Data(), metadata.UDPAddr())
	}
}

func naiveTestUoT(t *testing.T, link string) {
	t.Helper()
	proxy, err := GetMihomoAdapterForCheck(link, CheckDialer{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	if !proxy.SupportUDP() {
		t.Fatal("imported node did not enable UoT")
	}
	target := netip.MustParseAddrPort("192.0.2.17:5353")
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	pc, err := proxy.ListenPacketContext(ctx, &C.Metadata{NetWork: C.UDP, DstIP: target.Addr(), DstPort: target.Port()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	if err := pc.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	const body = "Sublink UoT fixture"
	if _, err := pc.WriteTo([]byte(body), net.UDPAddrFromAddrPort(target)); err != nil {
		t.Fatal(err)
	}
	var buf [64]byte
	n, from, err := pc.ReadFrom(buf[:])
	if err != nil || from.String() != target.String() || string(buf[:n]) != body {
		t.Fatalf("invalid UoT response: %v, %v", from, err)
	}
}

func naiveTestCertificates(t *testing.T) (string, string) {
	t.Helper()
	key, _, _ := testutil.GenerateECDSAKey(t)
	now := time.Now()
	cert := x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "NaiveProxy fixture"}, DNSNames: []string{"proxy.example"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), BasicConstraintsValid: true, IsCA: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, &cert, &cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	privateDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: privateDER}))
}

func TestNaiveNodeChecksUseNativeTunnel(t *testing.T) {
	const target = "http://192.0.2.17/fixture"
	cert, key := naiveTestCertificates(t)
	for _, transport := range []string{"http", "https", "quic"} {
		t.Run(transport, func(t *testing.T) {
			server := inbound.NaiveOption{
				BaseOption: inbound.BaseOption{NameStr: "fixture", Listen: "127.0.0.1", Port: "0"},
				Users:      inbound.AuthUsers{{Username: "user", Password: "password"}},
			}
			if transport != "http" {
				server.Certificate, server.PrivateKey = cert, key
			}
			if transport == "quic" {
				server.Network = []string{"udp"}
			}
			listener, err := inbound.NewNaive(&server)
			if err != nil {
				t.Fatal(err)
			}
			tunnel := &naiveCheckTunnel{}
			if err := listener.Listen(tunnel); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			addr, err := netip.ParseAddrPort(listener.Address())
			if err != nil {
				t.Fatal(err)
			}

			node := map[string]any{"name": "local fixture", "type": "naive", "protocol": transport,
				"server": addr.Addr().String(), "port": addr.Port(), "username": "user", "password": "password"}
			if transport != "http" {
				node["sni"], node["ca"] = "proxy.example", cert
			}
			link := func() string {
				t.Helper()
				raw, err := yaml.Marshal(node)
				if err != nil {
					t.Fatal(err)
				}
				var proxy protocol.Proxy
				if err := yaml.Unmarshal(raw, &proxy); err != nil {
					t.Fatal(err)
				}
				result, err := protocol.EncodeProxyLink(proxy)
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			checkDelay := func() error {
				_, _, _, err := MihomoDelayTest(link(), target, 4*time.Second, true, false, "", false, "", CheckDialer{})
				return err
			}
			if err := checkDelay(); err != nil {
				t.Fatalf("authenticated delay check: %v", err)
			}
			_, _, size, _, _, err := MihomoSpeedTest(link(), target, 4*time.Second, false, "", false, "", "average", 100, CheckDialer{})
			if err != nil || size != int64(len(naiveTestBody)) || tunnel.delivered.Load() < 2 {
				t.Fatalf("downloaded %d bytes; authenticated requests %d: %v", size, tunnel.delivered.Load(), err)
			}
			for _, version := range []int{1, 2} {
				node["udp"], node["udp-over-tcp"], node["udp-over-tcp-version"] = true, true, version
				t.Run(fmt.Sprintf("uot-v%d", version), func(t *testing.T) { naiveTestUoT(t, link()) })
			}
			before := tunnel.delivered.Load()
			node["password"] = "wrong"
			if err := checkDelay(); err == nil {
				t.Fatal("wrong password passed the node check")
			}
			if transport != "http" {
				node["password"], node["sni"] = "password", "wrong.example"
				if err := checkDelay(); err == nil {
					t.Fatal("wrong certificate hostname passed the node check")
				}
			}
			if tunnel.delivered.Load() != before {
				t.Fatal("rejected check reached the destination")
			}
		})
	}
}
