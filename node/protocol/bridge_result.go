package protocol

import (
	"errors"
	"strings"

	"gopkg.in/yaml.v3"
)

type bridgeNodeIdentity struct {
	Name string `yaml:"name"`
	Tag  string `yaml:"tag"`
	Type string `yaml:"type"`
}

// ValidateClashBridgeResult detects converters that silently discard nodes of
// an opted-in protocol. For example, an older Sub-Store predating Naive
// support may return HTTP 200 yet omit every Naive node in a mixed subscription.
func ValidateClashBridgeResult(source, converted []byte) error {
	var input struct {
		Proxies []bridgeNodeIdentity `yaml:"proxies"`
	}
	if yaml.Unmarshal(source, &input) != nil {
		return nil
	}
	expected := make(map[string]string)
	for _, p := range input.Proxies {
		if spec, ok := getProtocolByName(p.Type).(interface{ preserveClashBridgeExtra() bool }); ok && spec.preserveClashBridgeExtra() {
			expected[p.Name] = p.Type
		}
	}
	if len(expected) == 0 {
		return nil
	}
	var nodes []bridgeNodeIdentity
	if err := yaml.Unmarshal(converted, &nodes); err != nil {
		var config struct {
			Proxies   []bridgeNodeIdentity `yaml:"proxies"`
			Outbounds []bridgeNodeIdentity `yaml:"outbounds"`
		}
		if err := yaml.Unmarshal(converted, &config); err != nil {
			return errors.New("Sub-Store did not return a structured proxy list for a supported protocol")
		}
		nodes = append(config.Proxies, config.Outbounds...)
	}
	for _, p := range nodes {
		name := p.Name
		if name == "" {
			name = p.Tag
		}
		if kind, ok := expected[name]; ok && strings.EqualFold(p.Type, kind) {
			delete(expected, name)
		}
	}
	if len(expected) != 0 {
		return errors.New("Sub-Store discarded a compatible proxy node; use a sidecar version supporting the requested protocol")
	}
	return nil
}
