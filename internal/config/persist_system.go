package config

import (
	"fmt"

	"github.com/yibaiba/hideck/internal/outbound"
	yaml "go.yaml.in/yaml/v3"
)

func UpdateSystemInFile(path string, system SystemConfig) error {
	return updateConfigInFile(path, func(root *yaml.Node) error {
		systemNode := getMapValue(root, "system")
		if systemNode == nil || systemNode.Kind != yaml.MappingNode {
			systemNode = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			setMapNode(root, "system", systemNode)
		}
		setMapBool(systemNode, "openwrt_dynamic_interfaces", system.OpenWRTDynamicInterfaces)
		return nil
	})
}

func UpdateCallNumberDailyLimitInFile(path string, limit outbound.CallNumberDaily) error {
	return updateConfigInFile(path, func(root *yaml.Node) error {
		node := root
		for _, key := range []string{"outbound_limits", "call_number_daily"} {
			child := getMapValue(node, key)
			if child == nil || (child.Kind == yaml.ScalarNode && child.Tag == "!!null") {
				child = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				setMapNode(node, key, child)
			}
			if child.Kind != yaml.MappingNode {
				return fmt.Errorf("%s 必须是 YAML 映射", key)
			}
			node = child
		}
		setMapInt(node, "per_day", limit.PerDay)
		setMapScalar(node, "timezone", limit.Zone)
		return nil
	})
}

func UpdateAutoAnswerDeviceInFile(path, deviceID string, config AutoAnswerDeviceConfig) error {
	return updateConfigInFile(path, func(root *yaml.Node) error {
		autoAnswerNode := ensureAutoAnswerNode(root)
		devicesNode := getMapValue(autoAnswerNode, "devices")
		if devicesNode == nil || devicesNode.Kind != yaml.MappingNode {
			devicesNode = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			setMapNode(autoAnswerNode, "devices", devicesNode)
		}
		deviceNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setMapBool(deviceNode, "enabled", config.Enabled)
		setMapInt(deviceNode, "delay_seconds", config.DelaySeconds)
		setMapNode(devicesNode, deviceID, deviceNode)
		return nil
	})
}

func UpdateAutoAnswerAudioFileInFile(path, audioFile string) error {
	return updateConfigInFile(path, func(root *yaml.Node) error {
		setMapScalar(ensureAutoAnswerNode(root), "audio_file", audioFile)
		return nil
	})
}

func ensureAutoAnswerNode(root *yaml.Node) *yaml.Node {
	systemNode := getMapValue(root, "system")
	if systemNode == nil || systemNode.Kind != yaml.MappingNode {
		systemNode = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setMapNode(root, "system", systemNode)
	}
	autoAnswerNode := getMapValue(systemNode, "auto_answer")
	if autoAnswerNode == nil || autoAnswerNode.Kind != yaml.MappingNode {
		autoAnswerNode = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setMapNode(systemNode, "auto_answer", autoAnswerNode)
	}
	return autoAnswerNode
}
