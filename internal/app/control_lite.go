//go:build lite && !liteweb

package app

import (
	"errors"

	"streambridge/internal/config"
	"streambridge/internal/control"
)

const Lite = true
const LiteWeb = false
const Edition = "lite"

var errONVIF = errors.New("ONVIF requires the standard edition of StreamBridge")

func CheckFeatures(cfg *config.Config) error {
	if len(cfg.VariableNamespaces) != 0 {
		return errors.New("variable_namespaces requires the standard edition with run --web")
	}
	if cfg.VariablePersistence != nil && *cfg.VariablePersistence {
		return errors.New("variable_persistence requires the standard edition with run --web")
	}
	if cfg.HasWorkflowDeployment() {
		return errors.New("workflow_set and workflow_set_file require the standard edition with run --web")
	}
	if cfg.HasMQTT() {
		return errors.New("MQTT overlays require the standard edition of StreamBridge")
	}
	if len(cfg.Filters) > 0 || cfg.FilterCPULimitPercent > 0 {
		return errors.New("video filters require the standard edition of StreamBridge")
	}
	for _, c := range cfg.Sources {
		if c.VirtualSource != nil {
			return errors.New("virtual_source requires the standard edition of StreamBridge")
		}
		if len(c.VirtualChannels) > 0 {
			return errors.New("virtual channels require the standard edition of StreamBridge")
		}
		if c.Composite != nil {
			return errors.New("composite sources require the standard edition of StreamBridge")
		}
		if c.Recording.Enabled() {
			return errors.New("recording requires the standard edition of StreamBridge")
		}
		if len(c.SRTOutputs) > 0 || len(c.WHIPOutputs) > 0 {
			return errors.New("SRT and WHIP outputs require the standard edition of StreamBridge")
		}
		if c.ONVIF.Endpoint != "" {
			return errONVIF
		}
	}
	return nil
}

func newController(config.ONVIFConfig) (control.PTZ, error) { return nil, errONVIF }
