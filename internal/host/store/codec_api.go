package store

import (
	"errors"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domdns "github.com/wentf9/xops-cli/core/domain/dns"
	"github.com/wentf9/xops-cli/core/domain/execution"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/internal/host/store/yamlcodec"
)

type (
	ConfigDocument     = yamlcodec.ConfigDocument
	VaultConfigDTO     = yamlcodec.VaultConfigDTO
	VaultStoreDTO      = yamlcodec.VaultStoreDTO
	PolicyConfigDTO    = yamlcodec.PolicyConfigDTO
	DNSConfigDTO       = yamlcodec.DNSConfigDTO
	AdHocRuleDTO       = yamlcodec.AdHocRuleDTO
	NodeOverrideDTO    = yamlcodec.NodeOverrideDTO
	GuardrailConfigDTO = yamlcodec.GuardrailConfigDTO
	MCPConfigDTO       = yamlcodec.MCPConfigDTO
	MCPAuthDTO         = yamlcodec.MCPAuthDTO
	ZModemConfigDTO    = yamlcodec.ZModemConfigDTO
	InventoryConfigDTO = yamlcodec.InventoryConfigDTO
	HostDTO            = yamlcodec.HostDTO
	LaunchProfileDTO   = yamlcodec.LaunchProfileDTO
	NodeDTO            = yamlcodec.NodeDTO
	OptionLayerDTO     = yamlcodec.OptionLayerDTO
)

func DecodeConfigDocumentYAML(raw []byte) (ConfigDocument, inventory.Graph, error) {
	doc, graph, err := yamlcodec.DecodeConfigDocumentYAML(raw)
	if errors.Is(err, yamlcodec.ErrUnsupportedSchemaVersion) {
		return doc, graph, domi18n.WrapSentinel(ErrUnsupportedSchemaVersion, err, yamlcodec.ErrUnsupportedSchemaVersion)
	}
	return doc, graph, err
}

func EncodeConfigDocumentYAML(doc ConfigDocument) ([]byte, error) {
	out, err := yamlcodec.EncodeConfigDocumentYAML(doc)
	if errors.Is(err, yamlcodec.ErrUnsupportedSchemaVersion) {
		return nil, domi18n.WrapSentinel(ErrUnsupportedSchemaVersion, err, yamlcodec.ErrUnsupportedSchemaVersion)
	}
	return out, err
}

func EncodeInventoryGraphDTO(g inventory.Graph) (InventoryConfigDTO, error) {
	return yamlcodec.EncodeInventoryGraphDTO(g)
}

func DecodeOptionLayerDTO(dto *OptionLayerDTO) (option.OptionLayer, error) {
	return yamlcodec.DecodeOptionLayerDTO(dto)
}

func DecodeNodeOverridesDTO(entries map[string]NodeOverrideDTO) (security.NodeOverrides, error) {
	return yamlcodec.DecodeNodeOverridesDTO(entries)
}

func DecodeLaunchProfileDTO(dto *LaunchProfileDTO) (algebraic.Option[execution.LaunchProfile], error) {
	return yamlcodec.DecodeLaunchProfileDTO(dto)
}

func DecodeDNSConfigDTO(dto *DNSConfigDTO) (domdns.Config, error) {
	return yamlcodec.DecodeDNSConfigDTO(dto)
}

func DecodeAdHocRulesDTO(dtos []AdHocRuleDTO) (inventory.AdHocRuleSet, error) {
	return yamlcodec.DecodeAdHocRulesDTO(dtos)
}

func DecodeZModemConfigDTO(dto *ZModemConfigDTO) (zmodem.Config, error) {
	return yamlcodec.DecodeZModemConfigDTO(dto)
}
