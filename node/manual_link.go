package node

import (
	"encoding/json"
	"errors"
	"strings"

	"sublink/models"
	"sublink/node/protocol"
)

var ErrInvalidManualLink = errors.New("invalid node link")

// AddManualLink imports a single link using the registry and the configured
// cross-airport deduplication policy. The returned duplicate is a skipped import.
func AddManualLink(record *models.Node, link string, crossAirportDedup bool) (*models.Node, error) {
	identity, err := protocol.ExtractLinkIdentity(link)
	if err != nil {
		return nil, ErrInvalidManualLink
	}
	if strings.TrimSpace(record.Name) == "" {
		record.Name = models.GenerateUniqueNodeName(identity.Name, 0, nil)
	} else if err := models.EnsureNodeNameAvailable(record.Name, 0); err != nil {
		return nil, err
	}
	record.Link = link
	record.LinkName = identity.Name
	record.LinkAddress = identity.Address
	record.LinkHost = identity.Host
	record.LinkPort = identity.Port
	record.Protocol = protocol.GetProtocolFromLink(link)

	if proxy, err := protocol.LinkToProxy(protocol.Urls{Url: link, RealityMLKEM: record.MihomoRealityMLKEMSource}, protocol.OutputConfig{}); err == nil {
		record.ContentHash = protocol.GenerateProxyContentHash(proxy)
		if record.ContentHash != "" {
			var duplicate *models.Node
			if crossAirportDedup {
				duplicate, _ = models.GetNodeByContentHash(record.ContentHash)
			} else {
				duplicate, _ = models.GetNodeByContentHashAndSourceID(record.ContentHash, 0)
			}
			if duplicate != nil {
				return duplicate, nil
			}
		}
	}
	return nil, record.Add()
}

// DuplicateNodeContent reports the existing node that owns the same connection.
type DuplicateNodeContent struct {
	Node *models.Node
}

func (*DuplicateNodeContent) Error() string { return "node connection already exists" }

// PrepareManualLinkUpdate applies registry-derived metadata and checks uniqueness before saving.
func PrepareManualLinkUpdate(record *models.Node, link, name, group string) error {
	if protocol.IsWireGuardConfig(link) {
		wg, err := protocol.ParseWireGuardConfig(link)
		if err != nil {
			return ErrInvalidManualLink
		}
		link = protocol.EncodeWireGuardURL(wg)
	}
	identity, err := protocol.ExtractLinkIdentity(link)
	if err != nil {
		return ErrInvalidManualLink
	}
	if strings.TrimSpace(name) == "" {
		name = models.GenerateUniqueNodeNameWithSource(identity.Name, record.Source, record.ID, nil)
	} else if err := models.EnsureNodeNameAvailable(name, record.ID); err != nil {
		return err
	}
	if link != record.Link {
		record.ClashExtra = ""
		old, oldErr := protocol.DecodeVLESSURL(record.Link)
		vless, newErr := protocol.DecodeVLESSURL(link)
		if oldErr != nil || newErr != nil || old.Query.SupportX25519MLKEM768 != nil ||
			old.Uuid != vless.Uuid || old.Server != vless.Server || old.Port != vless.Port || vless.Query.Security != "reality" {
			record.MihomoRealityMLKEMSource = nil
		}
	}
	record.Name, record.Group, record.Link = name, group, link
	record.LinkName, record.LinkAddress, record.LinkHost, record.LinkPort = identity.Name, identity.Address, identity.Host, identity.Port
	record.Protocol = protocol.GetProtocolFromLink(link)
	if vless, err := protocol.DecodeVLESSURL(link); err == nil && vless.Query.Security == "reality" && vless.Query.SupportX25519MLKEM768 != nil {
		record.MihomoRealityMLKEMSource = vless.Query.SupportX25519MLKEM768
	}
	proxy, err := protocol.LinkToProxy(protocol.Urls{Url: link, RealityMLKEM: record.MihomoRealityMLKEMSource}, protocol.OutputConfig{})
	if err != nil {
		return nil
	}
	hash := protocol.GenerateProxyContentHash(proxy)
	if hash == "" || hash == record.ContentHash {
		return nil
	}
	setting, _ := models.GetSetting("cross_airport_dedup_enabled")
	var duplicate *models.Node
	if setting == "false" {
		duplicate, _ = models.GetOtherNodeByContentHashAndSourceID(hash, record.SourceID, record.ID)
	} else {
		duplicate, _ = models.GetOtherNodeByContentHash(hash, record.ID)
	}
	if duplicate != nil {
		return &DuplicateNodeContent{Node: duplicate}
	}
	record.ContentHash = hash
	return nil
}

// UpdateRawLink applies the protocol's field editor and updates derived metadata.
func UpdateRawLink(record *models.Node, fields map[string]any) error {
	// Keep the fork's per-target override independently of the upstream URI field.
	value, hasOverride := fields["MihomoRealityMLKEM"]
	if hasOverride {
		mode, ok := value.(string)
		if !ok || (mode != "" && mode != "enable" && mode != "disable") {
			return errors.New("无效的 Mihomo REALITY MLKEM 设置")
		}
		record.MihomoRealityMLKEM = mode
		delete(fields, "MihomoRealityMLKEM")
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return ErrInvalidManualLink
	}
	link, err := protocol.UpdateNodeLinkFields(record.Link, string(data))
	if err != nil {
		return ErrInvalidManualLink
	}
	if hasOverride {
		vless, err := protocol.DecodeVLESSURL(link)
		if err != nil || vless.Query.Security != "reality" {
			return errors.New("仅 VLESS REALITY 节点支持 Mihomo REALITY MLKEM")
		}
	}
	if value, present := fields["Query.SupportX25519MLKEM768"]; present {
		// Preserve historical source metadata when the UI resubmits an unchanged empty field.
		old, oldErr := protocol.DecodeVLESSURL(record.Link)
		updated, newErr := protocol.DecodeVLESSURL(link)
		if oldErr == nil && newErr == nil && (old.Query.SupportX25519MLKEM768 != nil || (value != nil && value != "")) {
			record.MihomoRealityMLKEMSource = updated.Query.SupportX25519MLKEM768
		}
	}
	existing, conflict, err := models.FindNodeLinkConflict(link, record.ID)
	if err != nil {
		return err
	}
	if conflict {
		return &DuplicateNodeContent{Node: &existing}
	}
	name := record.Name
	if record.ShouldSyncNameFromLink() {
		identity, err := protocol.ExtractLinkIdentity(link)
		if err != nil {
			return ErrInvalidManualLink
		}
		if identity.Name != "" {
			name = identity.Name
		}
	}
	if err := PrepareManualLinkUpdate(record, link, name, record.Group); err != nil {
		return err
	}
	return record.Update(false)
}
