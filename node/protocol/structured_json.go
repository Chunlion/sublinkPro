package protocol

import (
	"bytes"
	"encoding/json"

	"gopkg.in/yaml.v3"
)

// namedJSONProxyDecoder allows a protocol to import another client's explicit
// outbound JSON representation without guessing a protocol from a plain URL.
type namedJSONProxyDecoder interface {
	decodeOutboundJSON(json.RawMessage) (Proxy, error)
}

// Standalone client configurations can identify a protocol through their
// own explicit schema rather than a type field.
type standaloneJSONProxyDecoder interface {
	decodeStandaloneJSON(json.RawMessage) (Proxy, bool, error)
}

func decodeStandaloneProxyJSON(data json.RawMessage) (Proxy, bool, error) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	for _, protocol := range protocolList {
		if decoder, ok := protocol.(standaloneJSONProxyDecoder); ok {
			if proxy, recognized, err := decoder.decodeStandaloneJSON(data); recognized {
				return proxy, true, err
			}
		}
	}
	return Proxy{}, false, nil
}

// DecodeStructuredProxyJSON accepts a single explicitly typed node, an array
// (including Sub-Store JSON output), or a sing-box outbounds object. It returns
// recognized even when a supported node is invalid, so callers do not treat an
// incomplete import as an authoritative subscription snapshot.
func DecodeStructuredProxyJSON(data []byte) (proxies []Proxy, recognized, incomplete bool) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || !json.Valid(data) {
		return nil, false, false
	}
	var entries []json.RawMessage
	switch data[0] {
	case '[':
		if json.Unmarshal(data, &entries) != nil {
			return nil, false, false
		}
	case '{':
		if proxy, recognized, err := decodeStandaloneProxyJSON(data); recognized {
			if err != nil {
				return nil, true, true
			}
			return []Proxy{proxy}, true, false
		}
		var wrapper struct {
			Outbounds []json.RawMessage `json:"outbounds"`
		}
		if json.Unmarshal(data, &wrapper) != nil {
			return nil, false, false
		}
		if wrapper.Outbounds != nil {
			entries = wrapper.Outbounds
		} else {
			entries = []json.RawMessage{data}
		}
	default:
		return nil, false, false
	}
	for _, raw := range entries {
		var shape struct {
			Type       string          `json:"type"`
			Port       json.RawMessage `json:"port"`
			ServerPort json.RawMessage `json:"server_port"`
		}
		if json.Unmarshal(raw, &shape) != nil {
			incomplete = true
			continue
		}
		switch shape.Type {
		case "direct", "block", "dns", "selector", "urltest", "url-test":
			// Routing-only sing-box outbounds are not connection nodes.
			continue
		}
		registered := getProtocolByName(shape.Type)
		if registered == nil {
			// Non-proxy sing-box outbounds may contain routes or selector state;
			// this is a node importer, never import those as proxies.
			incomplete = true
			continue
		}
		if _, ok := registered.(ProxyCapable); !ok {
			incomplete = true
			continue
		}
		var result Proxy
		var err error
		if len(shape.ServerPort) != 0 {
			decoder, ok := registered.(namedJSONProxyDecoder)
			if !ok {
				incomplete = true
				continue
			}
			recognized = true
			result, err = decoder.decodeOutboundJSON(raw)
		} else if len(shape.Port) != 0 {
			recognized = true
			err = yaml.Unmarshal(raw, &result)
			if err == nil {
				_, err = EncodeProxyLink(result)
			}
		} else {
			// A typed registered protocol with malformed/missing port should not
			// be silently mistaken for an unrelated JSON document.
			if _, ok := registered.(namedJSONProxyDecoder); ok {
				recognized = true
			}
			incomplete = true
			continue
		}
		if err != nil {
			incomplete = true
			continue
		}
		proxies = append(proxies, result)
	}
	return proxies, recognized, incomplete
}
