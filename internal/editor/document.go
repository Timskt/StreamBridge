package editor

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

// These wire types shadow nested config fields so only masked copies of the
// source, target and ONVIF credentials reach the browser.
type document struct {
	ActiveVariableNamespaces   config.VariableScopes `json:"active_variable_namespaces,omitempty"`
	VariablePersistenceDefault bool                  `json:"variable_persistence_default,omitempty"`
	Config                     view                  `json:"config"`
	Revision                   string                `json:"revision"`
	Application                string                `json:"application,omitempty"`
	RestartRequired            bool                  `json:"restart_required,omitempty"`
	RequiresStandard           bool                  `json:"requires_standard,omitempty"`
	Restore                    string                `json:"restore,omitempty"`
	CheckRuntime               bool                  `json:"check_runtime,omitempty"`
}

type view struct {
	VariableNamespaces    config.VariableScopes            `json:"variable_namespaces"`
	VariablePersistence   *bool                            `json:"variable_persistence,omitempty"`
	WorkflowSetFile       *string                          `json:"workflow_set_file,omitempty"`
	WorkflowSetInline     bool                             `json:"workflow_set_inline,omitempty"`
	Branding              *config.Branding                 `json:"branding"`
	MQTT                  *mqttView                        `json:"mqtt"`
	MQTTClients           postedList[mqttView]             `json:"mqtt_clients"`
	Webhooks              []webhookView                    `json:"webhooks"`
	Webhook               *webhookView                     `json:"webhook"`
	FilterMaxWorkers      int                              `json:"filter_max_workers"`
	FilterCPULimitPercent int                              `json:"filter_cpu_limit_percent"`
	MemoryLimitMiB        int                              `json:"memory_limit_mib"`
	MaxProcs              int                              `json:"max_procs"`
	RTSPListen            string                           `json:"rtsp_listen"`
	Filters               postedList[config.Filter]        `json:"filters"`
	DigitalCruises        postedList[config.DigitalCruise] `json:"digital_cruises,omitzero"`
	DigitalPresets        []config.DigitalPreset           `json:"digital_presets,omitzero"`
	SIP                   config.SIPConfig                 `json:"sip"`
	LogLevel              string                           `json:"log_level"`
	Sources               []sourceView                     `json:"sources"`
}

// Older clients may omit whole lists they cannot edit. An explicit [] or
// null still removes the list. Preserve the top-level strict decoding policy
// for every nested object, including lists of masked credentials.
type postedList[T any] []T

func (items *postedList[T]) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(raw, []byte("null")) {
		*items = postedList[T]{}
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode((*[]T)(items))
}

type webhookView struct {
	Key string `json:"_key,omitempty"`
	config.WebhookConfig
	Stored []string `json:"_stored,omitempty"`
	Clear  []string `json:"_clear,omitempty"`
}

type mqttView struct {
	config.MQTTConfig
	Key    string   `json:"_key,omitempty"`
	Stored []string `json:"_stored,omitempty"`
	Clear  []string `json:"_clear,omitempty"`
}

type virtualView struct {
	config.VirtualChannel
	Recording   *config.RecordingConfig `json:"recording"`
	Filter      *string                 `json:"filter,omitempty"`
	Key         string                  `json:"_key"`
	RTSPOutputs postedList[rtspView]    `json:"rtsp_outputs,omitzero"`
	Targets     postedList[targetView]  `json:"targets,omitzero"`
}

type sourceView struct {
	VirtualChannels postedList[virtualView] `json:"virtual_channels,omitzero"`
	config.Source
	RTSPOutputs postedList[rtspView]    `json:"rtsp_outputs"`
	SRTOutputs  postedList[srtView]     `json:"srt_outputs"`
	WHIPOutputs postedList[whipView]    `json:"whip_outputs"`
	Clear       []string                `json:"_clear,omitempty"`
	Key         string                  `json:"_key"`
	Stored      []string                `json:"_stored,omitempty"`
	ONVIF       *onvifView              `json:"onvif"`
	Recording   *config.RecordingConfig `json:"recording"`
	Targets     postedList[targetView]  `json:"targets"`
}

type srtView struct {
	config.SRTOutput
	Filter *string  `json:"filter"`
	Key    string   `json:"_key"`
	Stored []string `json:"_stored,omitempty"`
	Clear  []string `json:"_clear,omitempty"`
}

type whipView struct {
	config.WHIPOutput
	Filter *string  `json:"filter"`
	Key    string   `json:"_key"`
	Stored []string `json:"_stored,omitempty"`
	Clear  []string `json:"_clear,omitempty"`
}

type rtspView struct {
	config.RTSPOutput
	Filter *string  `json:"filter"`
	Key    string   `json:"_key"`
	Stored []string `json:"_stored,omitempty"`
	Clear  []string `json:"_clear,omitempty"`
}

type onvifView struct {
	config.ONVIFConfig
	Stored []string `json:"_stored,omitempty"`
}

type targetView struct {
	config.Platform
	Filter          *string            `json:"filter"`
	VirtualChannels postedList[string] `json:"virtual_channels,omitzero"`
	Key             string             `json:"_key"`
	Stored          []string           `json:"_stored,omitempty"`
}

func hide(value *string, field string, stored *[]string) {
	if *value != "" && !config.IsReference(*value) {
		*value = ""
		*stored = append(*stored, field)
	}
}

func mask(cfg config.Config, revision string) document {
	clients := make([]mqttView, len(cfg.MQTTClients))
	for i, client := range cfg.MQTTClients {
		entry := mqttView{MQTTConfig: client, Key: fmt.Sprint(i + 1)}
		hide(&entry.Broker, "broker", &entry.Stored)
		hide(&entry.Username, "username", &entry.Stored)
		hide(&entry.Password, "password", &entry.Stored)
		clients[i] = entry
	}
	out := view{Branding: &cfg.Branding, SIP: cfg.SIP, LogLevel: cfg.LogLevel, RTSPListen: cfg.RTSPListen, Filters: cfg.Filters, FilterMaxWorkers: cfg.FilterMaxWorkers, FilterCPULimitPercent: cfg.FilterCPULimitPercent, MQTTClients: clients,
		VariableNamespaces:  slices.Clone(cfg.VariableNamespaces),
		VariablePersistence: cfg.VariablePersistence,
		WorkflowSetFile:     &cfg.WorkflowSetFile,
		WorkflowSetInline:   cfg.WorkflowSet != nil,
		DigitalCruises:      cfg.DigitalCruises,
		DigitalPresets:      cfg.DigitalPresets,
		MemoryLimitMiB:      cfg.MemoryLimitMiB, MaxProcs: cfg.MaxProcs, MQTT: &mqttView{MQTTConfig: cfg.MQTT}, Webhook: &webhookView{WebhookConfig: cfg.Webhook}}
	hide(&out.MQTT.Broker, "broker", &out.MQTT.Stored)
	hide(&out.MQTT.Username, "username", &out.MQTT.Stored)
	hide(&out.MQTT.Password, "password", &out.MQTT.Stored)
	hide(&out.Webhook.Endpoint, "endpoint", &out.Webhook.Stored)
	hide(&out.Webhook.Secret, "secret", &out.Webhook.Stored)
	out.Webhooks = make([]webhookView, len(cfg.Webhooks))
	for i, receiver := range cfg.Webhooks {
		item := webhookView{WebhookConfig: receiver, Key: fmt.Sprint(i + 1)}
		hide(&item.Endpoint, "endpoint", &item.Stored)
		hide(&item.Secret, "secret", &item.Stored)
		out.Webhooks[i] = item
	}
	for i, source := range cfg.Sources {
		item := sourceView{
			Source: source, Key: fmt.Sprint(i + 1),
			ONVIF: &onvifView{ONVIFConfig: source.ONVIF}, Recording: new(source.Recording),
		}
		item.Source.ONVIF = config.ONVIFConfig{}
		item.Source.Targets = nil
		item.Source.RTSPOutputs = nil
		item.Source.SRTOutputs = nil
		item.Source.WHIPOutputs = nil
		item.Source.VirtualChannels = nil
		for j, channel := range source.VirtualChannels {
			v := virtualView{VirtualChannel: channel, Key: fmt.Sprintf("%s/v%d", item.Key, j+1), Recording: new(channel.Recording)}
			if channel.Filter != "" {
				v.Filter = new(channel.Filter)
			}
			v.VirtualChannel.RTSPOutputs, v.VirtualChannel.Targets = nil, nil
			v.RTSPOutputs, v.Targets = maskOutputs(v.Key, channel.RTSPOutputs, channel.Targets)
			item.VirtualChannels = append(item.VirtualChannels, v)
		}
		hide(&item.URL, "url", &item.Stored)
		hide(&item.BackupURL, "backup_url", &item.Stored)
		item.RTSPOutputs, item.Targets = maskOutputs(item.Key, source.RTSPOutputs, source.Targets)
		for j, output := range source.SRTOutputs {
			o := srtView{SRTOutput: output, Filter: new(output.Filter), Key: fmt.Sprintf("%d/s%d", i+1, j+1)}
			hide(&o.URL, "url", &o.Stored)
			item.SRTOutputs = append(item.SRTOutputs, o)
		}
		for j, output := range source.WHIPOutputs {
			o := whipView{WHIPOutput: output, Filter: new(output.Filter), Key: fmt.Sprintf("%d/w%d", i+1, j+1)}
			hide(&o.URL, "url", &o.Stored)
			item.WHIPOutputs = append(item.WHIPOutputs, o)
		}
		hide(&item.ONVIF.Username, "username", &item.ONVIF.Stored)
		hide(&item.ONVIF.Password, "password", &item.ONVIF.Stored)
		out.Sources = append(out.Sources, item)
	}
	return document{Config: out, Revision: revision, RequiresStandard: requiresStandard(&cfg), VariablePersistenceDefault: !app.Lite && (config.Config{}).PersistVariables()}
}

func maskOutputs(key string, outputs []config.RTSPOutput, targets []config.Platform) ([]rtspView, []targetView) {
	var rtsp []rtspView
	var gb []targetView
	for i, output := range outputs {
		o := rtspView{RTSPOutput: output, Filter: new(output.Filter), Key: fmt.Sprintf("%s/r%d", key, i+1)}
		hide(&o.Username, "username", &o.Stored)
		hide(&o.Password, "password", &o.Stored)
		hide(&o.PublishURL, "publish_url", &o.Stored)
		rtsp = append(rtsp, o)
	}
	for i, target := range targets {
		t := targetView{Platform: target, Filter: new(target.Filter), Key: fmt.Sprintf("%s/%d", key, i+1), VirtualChannels: target.VirtualChannels}
		t.Platform.VirtualChannels = nil
		hide(&t.Username, "username", &t.Stored)
		hide(&t.Password, "password", &t.Stored)
		gb = append(gb, t)
	}
	return rtsp, gb
}

func keep(value *string, previous string) {
	if *value == "" {
		*value = previous
	}
}

func (v mqttView) restore(old config.MQTTConfig) config.MQTTConfig {
	client := v.MQTTConfig
	// Older API clients omit this field. Clearing the mapping requires an
	// explicit empty list so an unrelated edit cannot silently reroute input.
	if client.VariableInputs == nil {
		client.VariableInputs = slices.Clone(old.VariableInputs)
	}
	if !slices.Contains(v.Clear, "broker") {
		keep(&client.Broker, old.Broker)
	}
	if !slices.Contains(v.Clear, "username") {
		keep(&client.Username, old.Username)
	}
	if !slices.Contains(v.Clear, "password") {
		keep(&client.Password, old.Password)
	}
	return client
}

// An older client omitting filter must never switch a masked output to the
// original picture. An explicit empty string requests an unbound output.
func restoreFilter(filter *string, previous string) string {
	if filter == nil {
		return previous
	}
	return *filter
}

func restoreOutputs(key string, rtsp []rtspView, gb []targetView, oldRTSP []config.RTSPOutput, oldGB []config.Platform) ([]config.RTSPOutput, []config.Platform, error) {
	var out []config.RTSPOutput
	var platforms []config.Platform
	if rtsp == nil {
		out = slices.Clone(oldRTSP)
	}
	if gb == nil {
		platforms = slices.Clone(oldGB)
	}
	outputs := make(map[string]config.RTSPOutput, len(oldRTSP))
	for j, o := range oldRTSP {
		outputs[fmt.Sprintf("%s/r%d", key, j+1)] = o
	}
	for _, entry := range rtsp {
		o := entry.RTSPOutput
		prev, ok := outputs[entry.Key]
		if !ok && entry.Key != "" {
			return nil, nil, errors.New("RTSP 输出引用已失效，请重新加载")
		}
		delete(outputs, entry.Key)
		o.Filter = restoreFilter(entry.Filter, prev.Filter)
		if !slices.Contains(entry.Clear, "username") {
			keep(&o.Username, prev.Username)
		}
		if !slices.Contains(entry.Clear, "password") {
			keep(&o.Password, prev.Password)
		}
		if !slices.Contains(entry.Clear, "publish_url") {
			keep(&o.PublishURL, prev.PublishURL)
		}
		out = append(out, o)
	}
	targets := make(map[string]config.Platform, len(oldGB))
	for j, t := range oldGB {
		targets[fmt.Sprintf("%s/%d", key, j+1)] = t
	}
	for _, entry := range gb {
		t := entry.Platform
		prev, ok := targets[entry.Key]
		if !ok && entry.Key != "" {
			return nil, nil, errors.New("目标引用已失效，请重新加载")
		}
		delete(targets, entry.Key)
		t.Filter = restoreFilter(entry.Filter, prev.Filter)
		t.VirtualChannels = entry.VirtualChannels
		if entry.VirtualChannels == nil {
			t.VirtualChannels = slices.Clone(prev.VirtualChannels)
		}
		keep(&t.Username, prev.Username)
		keep(&t.Password, prev.Password)
		platforms = append(platforms, t)
	}
	return out, platforms, nil
}

// Keys refer to the exact disk revision, independent of the order and IDs
// chosen in the form. Removing an item never shifts its credentials to another.
func (v view) restore(previous config.Config) (config.Config, error) {
	// Restoring just the masked address of an omitted integration could
	// inadvertently reactivate a paused receiver with its default settings.
	if v.Webhook == nil {
		v.Webhook = &webhookView{WebhookConfig: previous.Webhook}
	}
	if v.MQTT == nil {
		v.MQTT = &mqttView{MQTTConfig: previous.MQTT}
	}
	if v.Branding == nil {
		v.Branding = &previous.Branding
	}
	if v.Filters == nil {
		v.Filters = previous.Filters
	}
	if v.DigitalCruises == nil {
		v.DigitalCruises = previous.DigitalCruises
	}
	cfg := config.Config{SchemaVersion: config.CurrentSchemaVersion, Branding: *v.Branding, SIP: v.SIP, LogLevel: v.LogLevel, RTSPListen: v.RTSPListen, Filters: v.Filters, FilterMaxWorkers: v.FilterMaxWorkers, FilterCPULimitPercent: v.FilterCPULimitPercent,
		DigitalCruises: v.DigitalCruises,
		MemoryLimitMiB: v.MemoryLimitMiB, MaxProcs: v.MaxProcs, MQTT: v.MQTT.MQTTConfig, Webhook: v.Webhook.WebhookConfig}
	cfg.AssetVersions = previous.AssetVersions
	// Older editors omit the library. An explicit empty array clears it.
	cfg.DigitalPresets = previous.DigitalPresets
	if v.DigitalPresets != nil {
		cfg.DigitalPresets = v.DigitalPresets
	}
	cfg.VariableNamespaces = previous.VariableNamespaces
	if v.VariableNamespaces != nil {
		cfg.VariableNamespaces = v.VariableNamespaces
	}
	cfg.VariablePersistence = previous.VariablePersistence
	if v.VariablePersistence != nil {
		cfg.VariablePersistence = v.VariablePersistence
	}
	// An older editor omits this field. An explicit empty value removes it.
	cfg.WorkflowSetFile = previous.WorkflowSetFile
	cfg.WorkflowSet = previous.WorkflowSet
	if v.WorkflowSetFile != nil {
		cfg.WorkflowSetFile = *v.WorkflowSetFile
	}
	if v.MQTTClients == nil {
		cfg.MQTTClients = slices.Clone(previous.MQTTClients)
	}
	clients := make(map[string]config.MQTTConfig, len(previous.MQTTClients))
	for i, client := range previous.MQTTClients {
		clients[fmt.Sprint(i+1)] = client
	}
	for _, item := range v.MQTTClients {
		key := item.Key
		if key == "" && item.Broker == "" && item.ClientID != "" {
			// Older workspaces sent only the client ID. Restore only unambiguous matches.
			for id, client := range clients {
				if client.ClientID == item.ClientID {
					if key != "" {
						return cfg, errors.New("MQTT 客户端引用不明确，请重新加载")
					}
					key = id
				}
			}
		}
		prior, ok := clients[key]
		if !ok && key != "" {
			return cfg, errors.New("MQTT 客户端引用已失效，请重新加载")
		}
		delete(clients, key)
		cfg.MQTTClients = append(cfg.MQTTClients, item.restore(prior))
	}
	cfg.MQTT = v.MQTT.restore(previous.MQTT)
	if !slices.Contains(v.Webhook.Clear, "endpoint") {
		keep(&cfg.Webhook.Endpoint, previous.Webhook.Endpoint)
	}
	if !slices.Contains(v.Webhook.Clear, "secret") {
		keep(&cfg.Webhook.Secret, previous.Webhook.Secret)
	}
	// Older editors omit the list. An explicit empty list removes it.
	if v.Webhooks == nil {
		cfg.Webhooks = slices.Clone(previous.Webhooks)
	} else {
		prior := make(map[string]config.WebhookConfig, len(previous.Webhooks))
		for i, receiver := range previous.Webhooks {
			prior[fmt.Sprint(i+1)] = receiver
		}
		for _, item := range v.Webhooks {
			old, ok := prior[item.Key]
			if !ok && item.Key != "" {
				return cfg, errors.New("Webhook 接收方引用失效，请重新加载")
			}
			delete(prior, item.Key)
			if !slices.Contains(item.Clear, "endpoint") {
				keep(&item.Endpoint, old.Endpoint)
			}
			if !slices.Contains(item.Clear, "secret") {
				keep(&item.Secret, old.Secret)
			}
			cfg.Webhooks = append(cfg.Webhooks, item.WebhookConfig)
		}
	}
	old := make(map[string]config.Source, len(previous.Sources))
	for i, src := range previous.Sources {
		old[fmt.Sprint(i+1)] = src
	}
	for _, item := range v.Sources {
		src := item.Source
		src.Targets = nil
		src.RTSPOutputs = nil
		src.SRTOutputs = nil
		src.WHIPOutputs = nil
		prior, ok := old[item.Key]
		if !ok && item.Key != "" {
			return cfg, errors.New("摄像机引用已失效，请重新加载")
		}
		delete(old, item.Key)
		src.Recording = prior.Recording
		if item.Recording != nil {
			src.Recording = *item.Recording
		}
		src.VirtualChannels = nil
		if item.VirtualChannels == nil {
			src.VirtualChannels = slices.Clone(prior.VirtualChannels)
			for j := range src.VirtualChannels {
				// Export rewrites nested addresses on its private copy.
				ch := &src.VirtualChannels[j]
				ch.RTSPOutputs = slices.Clone(ch.RTSPOutputs)
				ch.Targets = slices.Clone(ch.Targets)
			}
		}
		previousVirtual := make(map[string]config.VirtualChannel, len(prior.VirtualChannels))
		for j, channel := range prior.VirtualChannels {
			previousVirtual[fmt.Sprintf("%s/v%d", item.Key, j+1)] = channel
		}
		for _, v := range item.VirtualChannels {
			channel := v.VirtualChannel
			priorChannel, ok := previousVirtual[v.Key]
			if !ok && v.Key != "" {
				return cfg, errors.New("虚拟通道引用已失效，请重新加载")
			}
			delete(previousVirtual, v.Key)
			channel.Recording = priorChannel.Recording
			if v.Recording != nil {
				channel.Recording = *v.Recording
			}
			channel.Filter = restoreFilter(v.Filter, priorChannel.Filter)
			var err error
			channel.RTSPOutputs, channel.Targets, err = restoreOutputs(v.Key, v.RTSPOutputs, v.Targets, priorChannel.RTSPOutputs, priorChannel.Targets)
			if err != nil {
				return cfg, err
			}
			src.VirtualChannels = append(src.VirtualChannels, channel)
		}
		keep(&src.URL, prior.URL)
		if !slices.Contains(item.Clear, "backup_url") {
			keep(&src.BackupURL, prior.BackupURL)
		}
		var err error
		src.RTSPOutputs, src.Targets, err = restoreOutputs(item.Key, item.RTSPOutputs, item.Targets, prior.RTSPOutputs, prior.Targets)
		if err != nil {
			return cfg, err
		}
		if item.SRTOutputs == nil {
			src.SRTOutputs = slices.Clone(prior.SRTOutputs)
		}
		srtOutputs := make(map[string]config.SRTOutput, len(prior.SRTOutputs))
		for j, output := range prior.SRTOutputs {
			srtOutputs[fmt.Sprintf("%s/s%d", item.Key, j+1)] = output
		}
		for _, entry := range item.SRTOutputs {
			output := entry.SRTOutput
			previous, ok := srtOutputs[entry.Key]
			if !ok && entry.Key != "" {
				return cfg, errors.New("SRT 输出引用已失效，请重新加载")
			}
			delete(srtOutputs, entry.Key)
			if slices.Contains(entry.Clear, "url") {
				continue
			}
			keep(&output.URL, previous.URL)
			output.Filter = restoreFilter(entry.Filter, previous.Filter)
			src.SRTOutputs = append(src.SRTOutputs, output)
		}
		if item.WHIPOutputs == nil {
			src.WHIPOutputs = slices.Clone(prior.WHIPOutputs)
		}
		whipOutputs := make(map[string]config.WHIPOutput, len(prior.WHIPOutputs))
		for j, output := range prior.WHIPOutputs {
			whipOutputs[fmt.Sprintf("%s/w%d", item.Key, j+1)] = output
		}
		for _, entry := range item.WHIPOutputs {
			output := entry.WHIPOutput
			previous, ok := whipOutputs[entry.Key]
			if !ok && entry.Key != "" {
				return cfg, errors.New("WHIP 输出引用已失效，请重新加载")
			}
			delete(whipOutputs, entry.Key)
			if slices.Contains(entry.Clear, "url") {
				continue
			}
			keep(&output.URL, previous.URL)
			output.Filter = restoreFilter(entry.Filter, previous.Filter)
			src.WHIPOutputs = append(src.WHIPOutputs, output)
		}
		src.ONVIF = prior.ONVIF
		if item.ONVIF != nil {
			src.ONVIF = item.ONVIF.ONVIFConfig
			if src.ONVIF.Endpoint != "" {
				keep(&src.ONVIF.Username, prior.ONVIF.Username)
				keep(&src.ONVIF.Password, prior.ONVIF.Password)
			}
		}
		cfg.Sources = append(cfg.Sources, src)
	}
	return cfg, cfg.ValidateTemplate()
}

func template(cfg *config.Config) {
	// Only active layer paths are portable. Local undo history can reference
	// files absent from a template or a business solution bundle.
	cfg.AssetVersions = nil
	replace := func(value *string, name string) {
		if !config.IsReference(*value) {
			*value = "${" + name + "}"
		}
	}
	if cfg.MQTT.Broker != "" {
		replace(&cfg.MQTT.Broker, "MQTT_BROKER")
	}
	if cfg.MQTT.Username != "" {
		replace(&cfg.MQTT.Username, "MQTT_USERNAME")
	}
	if cfg.MQTT.Password != "" {
		replace(&cfg.MQTT.Password, "MQTT_PASSWORD")
	}
	for i := range cfg.MQTTClients {
		prefix := fmt.Sprintf("MQTT_%d_", i+1)
		replace(&cfg.MQTTClients[i].Broker, prefix+"BROKER")
		if cfg.MQTTClients[i].Username != "" {
			replace(&cfg.MQTTClients[i].Username, prefix+"USERNAME")
		}
		if cfg.MQTTClients[i].Password != "" {
			replace(&cfg.MQTTClients[i].Password, prefix+"PASSWORD")
		}
	}
	for i := range cfg.Webhooks {
		prefix := fmt.Sprintf("WEBHOOK_%d_", i+1)
		replace(&cfg.Webhooks[i].Endpoint, prefix+"ENDPOINT")
		if cfg.Webhooks[i].Secret != "" {
			replace(&cfg.Webhooks[i].Secret, prefix+"SECRET")
		}
	}
	if cfg.Webhook.Endpoint != "" {
		replace(&cfg.Webhook.Endpoint, "WEBHOOK_ENDPOINT")
	}
	if cfg.Webhook.Secret != "" {
		replace(&cfg.Webhook.Secret, "WEBHOOK_SECRET")
	}
	for i := range cfg.Sources {
		source := &cfg.Sources[i]
		prefix := fmt.Sprintf("CAMERA_%d_", i+1)
		if source.Composite == nil && source.VirtualSource == nil {
			replace(&source.URL, prefix+"RTSP_URL")
		}
		if source.BackupURL != "" {
			replace(&source.BackupURL, prefix+"BACKUP_URL")
		}
		if source.Recording.Directory != "" {
			replace(&source.Recording.Directory, prefix+"RECORDING_DIR")
		}
		for j := range source.RTSPOutputs {
			o := &source.RTSPOutputs[j]
			name := fmt.Sprintf("%sOUTPUT_%d_", prefix, j+1)
			if o.PublishURL != "" {
				replace(&o.PublishURL, name+"PUBLISH_URL")
			}
			if o.Username != "" {
				replace(&o.Username, name+"USERNAME")
			}
			if o.Password != "" {
				replace(&o.Password, name+"PASSWORD")
			}
		}
		for j := range source.SRTOutputs {
			output := &source.SRTOutputs[j]
			if output.URL != "" {
				replace(&output.URL, fmt.Sprintf("%sSRT_OUTPUT_%d_URL", prefix, j+1))
			}
		}
		for j := range source.WHIPOutputs {
			output := &source.WHIPOutputs[j]
			if output.URL != "" {
				replace(&output.URL, fmt.Sprintf("%sWHIP_OUTPUT_%d_URL", prefix, j+1))
			}
		}
		if source.ONVIF.Endpoint != "" || source.ONVIF.Username != "" {
			replace(&source.ONVIF.Username, prefix+"ONVIF_USERNAME")
		}
		if source.ONVIF.Endpoint != "" || source.ONVIF.Password != "" {
			replace(&source.ONVIF.Password, prefix+"ONVIF_PASSWORD")
		}
		for j := range source.Targets {
			target := &source.Targets[j]
			name := fmt.Sprintf("%sGB_%d_", prefix, j+1)
			replace(&target.Username, name+"USERNAME")
			replace(&target.Password, name+"PASSWORD")
		}
		for j := range source.VirtualChannels {
			channel := &source.VirtualChannels[j]
			virtualPrefix := fmt.Sprintf("%sVIRTUAL_%d_", prefix, j+1)
			if channel.Recording.Directory != "" {
				replace(&channel.Recording.Directory, virtualPrefix+"RECORDING_DIR")
			}
			for k := range channel.RTSPOutputs {
				o := &channel.RTSPOutputs[k]
				name := fmt.Sprintf("%sOUTPUT_%d_", virtualPrefix, k+1)
				if o.PublishURL != "" {
					replace(&o.PublishURL, name+"PUBLISH_URL")
				}
				if o.Username != "" {
					replace(&o.Username, name+"USERNAME")
				}
				if o.Password != "" {
					replace(&o.Password, name+"PASSWORD")
				}
			}
			for k := range channel.Targets {
				target := &channel.Targets[k]
				name := fmt.Sprintf("%sGB_%d_", virtualPrefix, k+1)
				replace(&target.Username, name+"USERNAME")
				replace(&target.Password, name+"PASSWORD")
			}
		}
	}
}

func (s *Server) revision(data []byte) string {
	mac := hmac.New(sha256.New, []byte(s.code))
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) read() (config.Config, string, error) {
	var cfg config.Config
	info, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		cfg.SIP.ListenAddress = "127.0.0.1:5060"
		return cfg, "new", nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxConfigTemplateBytes {
		return cfg, "", errors.New("请选择可读取的普通 YAML 文件，最大 2 MiB")
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return cfg, "", errors.New("读取配置文件失败，请检查文件权限")
	}
	cfg, err = config.ParseTemplate(raw)
	if err != nil {
		return cfg, "", errors.New("请检查 YAML 格式、版本及字段名，仅支持单份配置文档")
	}
	if err := validateEditorAddresses(cfg); err != nil {
		return cfg, "", err
	}
	return cfg, s.revision(raw), nil
}

func validateEditorAddresses(cfg config.Config) error {
	invalidOutput := func(o config.RTSPOutput) bool { return strings.ContainsAny(o.Path, "@?:#") }
	invalidTarget := func(t config.Platform) bool { return strings.ContainsAny(t.Server, "@/?#") }
	for _, src := range cfg.Sources {
		if slices.ContainsFunc(src.RTSPOutputs, invalidOutput) {
			return errors.New("RTSP 读取路径不能包含认证信息或查询参数")
		}
		u, err := url.Parse(src.ONVIF.Endpoint)
		if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("请在文件中移除 ONVIF 地址中的认证信息、查询参数和片段")
		}
		if slices.ContainsFunc(src.Targets, invalidTarget) {
			return errors.New("SIP 服务器应为主机和端口，请在文件中检查服务器地址")
		}
		for _, channel := range src.VirtualChannels {
			if slices.ContainsFunc(channel.RTSPOutputs, invalidOutput) || slices.ContainsFunc(channel.Targets, invalidTarget) {
				return errors.New("请检查虚拟通道的 RTSP 路径和 SIP 服务器地址")
			}
		}
	}
	return nil
}

// Lite-Web's feature check is structural. Standard's also probes local
// executables and assets, so leave that work to trial and activation.
func requiresStandard(cfg *config.Config) bool {
	return app.LiteWeb && app.CheckFeatures(cfg) != nil
}

const standardTemplateRequired = "这份配置包含 Standard 专属功能。请使用 Standard 版，或先在配置文件中移除这些功能。"

func (s *Server) handleDocument(ctx context.Context, w http.ResponseWriter, path string, input document) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, revision, err := s.read()
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if path == "/api/config" {
		result := mask(old, revision)
		result.ActiveVariableNamespaces = s.availableScopes()
		result.Application, result.RestartRequired = s.configApplication(revision)
		respond(w, 200, result)
		return
	}
	if path == "/api/history" {
		s.listHistory(w, old, revision)
		return
	}
	if revision != input.Revision {
		fail(w, 409, "磁盘配置已更改，请重新加载")
		return
	}
	if path == "/api/reload" {
		if s.gateway == nil {
			fail(w, 400, "请随网关启动工作台")
			return
		}
		raw, err := os.ReadFile(s.path)
		if err != nil || s.revision(raw) != revision {
			fail(w, 409, "磁盘配置已更改，请重新加载")
			return
		}
		if !slices.Equal(s.availableScopes(), old.VariableNamespaces) {
			fail(w, http.StatusUnprocessableEntity, "变量命名空间已变更，请重启网关应用整份配置。")
			return
		}
		if err = s.gateway.Reload(raw); errors.Is(err, app.ErrRestart) {
			fail(w, 422, "监听、资源预算、录像、工作流部署文件名、变量命名空间、变量持久化或全局服务设置已变化，请重启网关应用整份配置。")
		} else if err != nil {
			if _, rejected := s.gateway.WorkflowDeployment(); rejected {
				_ = s.syncWorkflowDeployment()
			}
			fail(w, 422, "应用失败，网关继续使用原配置。请检查配置字段、环境变量和网关状态。")
		} else {
			if !app.Lite {
				s.syncVariableOverlays()
			}
			if err := s.syncWorkflowDeployment(); err != nil {
				fail(w, 422, "网关已应用配置，工作流沿用上次发布版本。请检查工作流容量与配置目录权限后重试。")
				return
			}
			respond(w, 200, map[string]bool{"ok": true})
		}
		return
	}
	if path == "/api/restore" {
		s.restoreRevision(w, input)
		return
	}
	cfg, err := input.Config.restore(old)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if app.Lite && hasStandardVariables(cfg) {
		fail(w, http.StatusUnprocessableEntity, standardVariablesRequired)
		return
	}
	if requiresStandard(&cfg) && (path == "/api/trial" || s.gateway != nil && path != "/api/export") {
		fail(w, http.StatusUnprocessableEntity, standardTemplateRequired)
		return
	}
	if path != "/api/export" && path != "/api/save" && !s.checkVariableNamespaces(w, cfg.VariableNamespaces) {
		return
	}
	if cfg.HasWorkflowDeployment() && path != "/api/export" && (!slices.Equal(cfg.VariableNamespaces, old.VariableNamespaces) || cfg.WorkflowSet != nil || cfg.WorkflowSetFile != old.WorkflowSetFile || path == "/api/validate" || path == "/api/preview" || path == "/api/trial" || input.CheckRuntime) {
		if err := ValidateWorkflowDeployment(s.path, &cfg); err != nil {
			fail(w, http.StatusUnprocessableEntity, "工作流部署未通过校验，请核对 YAML 内容、容量及部署权限")
			return
		}
	}
	if path == "/api/validate" {
		result := map[string]bool{"ok": true}
		if requiresStandard(&cfg) {
			result["requires_standard"] = true
		}
		respond(w, 200, result)
		return
	}
	if path == "/api/preview" {
		respond(w, 200, previewConfig(old, cfg))
		return
	}
	if path == "/api/export" {
		cfg.WorkflowSet = nil // portable workflows have a separate, paused export
		template(&cfg)
	}
	body, err := yaml.Marshal(cfg)
	if err != nil || len(body) > maxConfigTemplateBytes {
		fail(w, 400, "无法生成 YAML，请检查配置及大小")
		return
	}
	if path == "/api/export" {
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=gateway.template.yaml")
		_, _ = w.Write(body)
		return
	}
	if path == "/api/trial" || path == "/api/save" && s.gateway != nil && input.CheckRuntime {
		if !checkCandidate(body) {
			fail(w, 422, "试运行检查未通过，请核对环境变量、版本功能、编码器与素材。")
			return
		}
	}
	if err := checkVirtualCrops(ctx, cfg.Sources); err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if path == "/api/trial" {
		respond(w, 200, map[string]bool{"ok": true})
		return
	}
	if err := s.applyVariableNamespaces(cfg.VariableNamespaces, body, revision); err != nil {
		if errors.Is(err, errNamespaceConflict) {
			fail(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		if errors.Is(err, errConflict) {
			fail(w, 409, "磁盘配置已更改，请重新加载")
			return
		}
		fail(w, 500, "无法写入配置，请检查文件与目录权限，或导出脱敏模板")
		return
	}
	result := mask(cfg, s.revision(body))
	result.ActiveVariableNamespaces = s.availableScopes()
	result.Application, result.RestartRequired = s.candidateApplication(body)
	respond(w, 200, result)
}

func (s *Server) configApplication(revision string) (string, bool) {
	if s.gateway == nil {
		return "", false
	}
	raw, err := os.ReadFile(s.path)
	if err != nil || s.revision(raw) != revision {
		return "pending", false
	}
	return s.candidateApplication(raw)
}

func (s *Server) candidateApplication(raw []byte) (string, bool) {
	if s.gateway == nil {
		return "", false
	}
	running, ok := s.gateway.ConfigSnapshot()
	if !ok {
		return "pending", false
	}
	resolved, err := config.Parse(raw)
	if err != nil || requiresStandard(resolved) {
		return "invalid", false
	}
	if !slices.Equal(s.availableScopes(), resolved.VariableNamespaces) || app.RequiresRestart(&running, resolved) {
		return "restart", true
	}
	if len(previewConfig(running, *resolved).Changes) == 0 {
		if s.workflowDeploymentPending(resolved.WorkflowSet) {
			return "pending", false
		}
		return "applied", false
	}
	return "pending", false
}

var errConflict = errors.New("revision changed")

func (s *Server) save(data []byte, revision string) error {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()

	file, err := os.CreateTemp(filepath.Dir(s.path), ".streambridge-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	_, current, err := s.read()
	if err != nil {
		return err
	}
	if current != revision {
		return errConflict
	}
	if current != "new" {
		// A writable directory alone must not turn a read-only file editable.
		f, err := os.OpenFile(s.path, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		if err = f.Close(); err != nil {
			return err
		}
	}
	var previous []byte
	if current != "new" {
		previous, err = os.ReadFile(s.path)
		if err != nil || s.revision(previous) != current {
			return errConflict
		}
	}
	var oldHistory []configRevision
	historyChanged := false
	if previous != nil && !bytes.Equal(previous, data) {
		s.historyMu.Lock()
		oldHistory = s.history
		s.remember(current, previous)
		historyChanged = true
		if err := s.persistHistory(); err != nil {
			s.history = oldHistory
			s.historyMu.Unlock()
			return err
		}
		s.historyMu.Unlock()
	}
	if err := os.Rename(file.Name(), s.path); err != nil {
		if historyChanged {
			s.historyMu.Lock()
			s.history = oldHistory
			restoreErr := s.persistHistory()
			s.historyMu.Unlock()
			return errors.Join(err, restoreErr)
		}
		return err
	}
	return nil
}
