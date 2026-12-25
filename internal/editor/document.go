package editor

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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
	Config       view   `json:"config"`
	Revision     string `json:"revision"`
	Restore      string `json:"restore,omitempty"`
	CheckRuntime bool   `json:"check_runtime,omitempty"`
}

type view struct {
	Branding              config.Branding     `json:"branding"`
	MQTT                  mqttView            `json:"mqtt"`
	MQTTClients           []config.MQTTConfig `json:"mqtt_clients"`
	Webhook               webhookView         `json:"webhook"`
	FilterMaxWorkers      int                 `json:"filter_max_workers"`
	FilterCPULimitPercent int                 `json:"filter_cpu_limit_percent"`
	MemoryLimitMiB        int                 `json:"memory_limit_mib"`
	MaxProcs              int                 `json:"max_procs"`
	RTSPListen            string              `json:"rtsp_listen"`
	Filters               []config.Filter     `json:"filters"`
	SIP                   config.SIPConfig    `json:"sip"`
	LogLevel              string              `json:"log_level"`
	Sources               []sourceView        `json:"sources"`
}

type webhookView struct {
	config.WebhookConfig
	Stored []string `json:"_stored,omitempty"`
	Clear  []string `json:"_clear,omitempty"`
}

type mqttView struct {
	config.MQTTConfig
	Stored []string `json:"_stored,omitempty"`
	Clear  []string `json:"_clear,omitempty"`
}

type sourceView struct {
	config.Source
	RTSPOutputs []rtspView   `json:"rtsp_outputs"`
	SRTOutputs  []srtView    `json:"srt_outputs"`
	WHIPOutputs []whipView   `json:"whip_outputs"`
	Clear       []string     `json:"_clear,omitempty"`
	Key         string       `json:"_key"`
	Stored      []string     `json:"_stored,omitempty"`
	ONVIF       onvifView    `json:"onvif"`
	Targets     []targetView `json:"targets"`
}

type srtView struct {
	config.SRTOutput
	Key    string   `json:"_key"`
	Stored []string `json:"_stored,omitempty"`
	Clear  []string `json:"_clear,omitempty"`
}

type whipView struct {
	config.WHIPOutput
	Key    string   `json:"_key"`
	Stored []string `json:"_stored,omitempty"`
	Clear  []string `json:"_clear,omitempty"`
}

type rtspView struct {
	config.RTSPOutput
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
	Key    string   `json:"_key"`
	Stored []string `json:"_stored,omitempty"`
}

func hide(value *string, field string, stored *[]string) {
	if *value != "" && !config.IsReference(*value) {
		*value = ""
		*stored = append(*stored, field)
	}
}

func mask(cfg config.Config, revision string) document {
	clients := make([]config.MQTTConfig, len(cfg.MQTTClients))
	copy(clients, cfg.MQTTClients)
	for i := range clients {
		hide(&clients[i].Broker, "broker", new([]string))
		hide(&clients[i].Username, "username", new([]string))
		hide(&clients[i].Password, "password", new([]string))
	}
	out := view{Branding: cfg.Branding, SIP: cfg.SIP, LogLevel: cfg.LogLevel, RTSPListen: cfg.RTSPListen, Filters: cfg.Filters, FilterMaxWorkers: cfg.FilterMaxWorkers, FilterCPULimitPercent: cfg.FilterCPULimitPercent, MQTTClients: clients,
		MemoryLimitMiB: cfg.MemoryLimitMiB, MaxProcs: cfg.MaxProcs, MQTT: mqttView{MQTTConfig: cfg.MQTT}, Webhook: webhookView{WebhookConfig: cfg.Webhook}}
	hide(&out.MQTT.Broker, "broker", &out.MQTT.Stored)
	hide(&out.MQTT.Username, "username", &out.MQTT.Stored)
	hide(&out.MQTT.Password, "password", &out.MQTT.Stored)
	hide(&out.Webhook.Endpoint, "endpoint", &out.Webhook.Stored)
	hide(&out.Webhook.Secret, "secret", &out.Webhook.Stored)
	for i, source := range cfg.Sources {
		item := sourceView{Source: source, Key: fmt.Sprint(i + 1), ONVIF: onvifView{ONVIFConfig: source.ONVIF}}
		item.Source.ONVIF = config.ONVIFConfig{}
		item.Source.Targets = nil
		item.Source.RTSPOutputs = nil
		item.Source.SRTOutputs = nil
		item.Source.WHIPOutputs = nil
		for channelIndex := range item.VirtualChannels {
			channel := &item.VirtualChannels[channelIndex]
			for outputIndex := range channel.RTSPOutputs {
				output := &channel.RTSPOutputs[outputIndex]
				hide(&output.Username, "username", &item.Stored)
				hide(&output.Password, "password", &item.Stored)
			}
		}
		hide(&item.URL, "url", &item.Stored)
		hide(&item.BackupURL, "backup_url", &item.Stored)
		for j, output := range source.RTSPOutputs {
			o := rtspView{RTSPOutput: output, Key: fmt.Sprintf("%d/r%d", i+1, j+1)}
			hide(&o.Username, "username", &o.Stored)
			hide(&o.Password, "password", &o.Stored)
			hide(&o.PublishURL, "publish_url", &o.Stored)
			item.RTSPOutputs = append(item.RTSPOutputs, o)
		}
		for j, output := range source.SRTOutputs {
			o := srtView{SRTOutput: output, Key: fmt.Sprintf("%d/s%d", i+1, j+1)}
			hide(&o.URL, "url", &o.Stored)
			item.SRTOutputs = append(item.SRTOutputs, o)
		}
		for j, output := range source.WHIPOutputs {
			o := whipView{WHIPOutput: output, Key: fmt.Sprintf("%d/w%d", i+1, j+1)}
			hide(&o.URL, "url", &o.Stored)
			item.WHIPOutputs = append(item.WHIPOutputs, o)
		}
		hide(&item.ONVIF.Username, "username", &item.ONVIF.Stored)
		hide(&item.ONVIF.Password, "password", &item.ONVIF.Stored)
		for j, target := range source.Targets {
			t := targetView{Platform: target, Key: fmt.Sprintf("%d/%d", i+1, j+1)}
			hide(&t.Username, "username", &t.Stored)
			hide(&t.Password, "password", &t.Stored)
			item.Targets = append(item.Targets, t)
		}
		for channelIndex := range item.Source.VirtualChannels {
			for targetIndex := range item.Source.VirtualChannels[channelIndex].Targets {
				target := &item.Source.VirtualChannels[channelIndex].Targets[targetIndex]
				hide(&target.Username, "username", &item.Stored)
				hide(&target.Password, "password", &item.Stored)
			}
		}
		out.Sources = append(out.Sources, item)
	}
	return document{Config: out, Revision: revision}
}

func keep(value *string, previous string) {
	if *value == "" {
		*value = previous
	}
}

// Keys refer to the exact disk revision, independent of the order and IDs
// chosen in the form. Removing an item never shifts its credentials to another.
func (v view) restore(previous config.Config) (config.Config, error) {
	cfg := config.Config{SchemaVersion: config.CurrentSchemaVersion, Branding: v.Branding, SIP: v.SIP, LogLevel: v.LogLevel, RTSPListen: v.RTSPListen, Filters: v.Filters, FilterMaxWorkers: v.FilterMaxWorkers, FilterCPULimitPercent: v.FilterCPULimitPercent, MQTTClients: v.MQTTClients,
		MemoryLimitMiB: v.MemoryLimitMiB, MaxProcs: v.MaxProcs, MQTT: v.MQTT.MQTTConfig, Webhook: v.Webhook.WebhookConfig}
	for i := range cfg.MQTTClients {
		if i < len(previous.MQTTClients) {
			keep(&cfg.MQTTClients[i].Broker, previous.MQTTClients[i].Broker)
			keep(&cfg.MQTTClients[i].Username, previous.MQTTClients[i].Username)
			keep(&cfg.MQTTClients[i].Password, previous.MQTTClients[i].Password)
		}
	}
	if !slices.Contains(v.MQTT.Clear, "broker") {
		keep(&cfg.MQTT.Broker, previous.MQTT.Broker)
	}
	if !slices.Contains(v.MQTT.Clear, "username") {
		keep(&cfg.MQTT.Username, previous.MQTT.Username)
	}
	if !slices.Contains(v.MQTT.Clear, "password") {
		keep(&cfg.MQTT.Password, previous.MQTT.Password)
	}
	if !slices.Contains(v.Webhook.Clear, "endpoint") {
		keep(&cfg.Webhook.Endpoint, previous.Webhook.Endpoint)
	}
	if !slices.Contains(v.Webhook.Clear, "secret") {
		keep(&cfg.Webhook.Secret, previous.Webhook.Secret)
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
		previousVirtual := make(map[string]config.VirtualChannel, len(prior.VirtualChannels))
		for _, channel := range prior.VirtualChannels {
			previousVirtual[channel.ID] = channel
		}
		for index := range src.VirtualChannels {
			channel := &src.VirtualChannels[index]
			previous, exists := previousVirtual[channel.ID]
			if !exists {
				continue
			}
			for outputIndex := range channel.RTSPOutputs {
				output := &channel.RTSPOutputs[outputIndex]
				if outputIndex < len(previous.RTSPOutputs) {
					priorOutput := previous.RTSPOutputs[outputIndex]
					keep(&output.Username, priorOutput.Username)
					keep(&output.Password, priorOutput.Password)
				}
			}
			for targetIndex := range channel.Targets {
				if targetIndex < len(previous.Targets) {
					keep(&channel.Targets[targetIndex].Username, previous.Targets[targetIndex].Username)
					keep(&channel.Targets[targetIndex].Password, previous.Targets[targetIndex].Password)
				}
			}
		}
		keep(&src.URL, prior.URL)
		if !slices.Contains(item.Clear, "backup_url") {
			keep(&src.BackupURL, prior.BackupURL)
		}
		outputs := make(map[string]config.RTSPOutput, len(prior.RTSPOutputs))
		for j, o := range prior.RTSPOutputs {
			outputs[fmt.Sprintf("%s/r%d", item.Key, j+1)] = o
		}
		for _, entry := range item.RTSPOutputs {
			o := entry.RTSPOutput
			prev, ok := outputs[entry.Key]
			if !ok && entry.Key != "" {
				return cfg, errors.New("RTSP 输出引用已失效，请重新加载")
			}
			delete(outputs, entry.Key)
			if !slices.Contains(entry.Clear, "username") {
				keep(&o.Username, prev.Username)
			}
			if !slices.Contains(entry.Clear, "password") {
				keep(&o.Password, prev.Password)
			}
			if !slices.Contains(entry.Clear, "publish_url") {
				keep(&o.PublishURL, prev.PublishURL)
			}
			src.RTSPOutputs = append(src.RTSPOutputs, o)
		}
		srtOutputs := make(map[string]config.SRTOutput, len(prior.SRTOutputs))
		for j, output := range prior.SRTOutputs {
			srtOutputs[fmt.Sprintf("%s/s%d", item.Key, j+1)] = output
		}
		for _, entry := range item.SRTOutputs {
			if slices.Contains(entry.Clear, "url") {
				continue
			}
			output := entry.SRTOutput
			previous, ok := srtOutputs[entry.Key]
			if !ok && entry.Key != "" {
				return cfg, errors.New("SRT 输出引用已失效，请重新加载")
			}
			delete(srtOutputs, entry.Key)
			keep(&output.URL, previous.URL)
			src.SRTOutputs = append(src.SRTOutputs, output)
		}
		whipOutputs := make(map[string]config.WHIPOutput, len(prior.WHIPOutputs))
		for j, output := range prior.WHIPOutputs {
			whipOutputs[fmt.Sprintf("%s/w%d", item.Key, j+1)] = output
		}
		for _, entry := range item.WHIPOutputs {
			if slices.Contains(entry.Clear, "url") {
				continue
			}
			output := entry.WHIPOutput
			previous, ok := whipOutputs[entry.Key]
			if !ok && entry.Key != "" {
				return cfg, errors.New("WHIP 输出引用已失效，请重新加载")
			}
			delete(whipOutputs, entry.Key)
			keep(&output.URL, previous.URL)
			src.WHIPOutputs = append(src.WHIPOutputs, output)
		}
		src.ONVIF = item.ONVIF.ONVIFConfig
		if src.ONVIF.Endpoint != "" {
			keep(&src.ONVIF.Username, prior.ONVIF.Username)
			keep(&src.ONVIF.Password, prior.ONVIF.Password)
		}
		targets := make(map[string]config.Platform, len(prior.Targets))
		for j, t := range prior.Targets {
			targets[fmt.Sprintf("%s/%d", item.Key, j+1)] = t
		}
		for _, entry := range item.Targets {
			t := entry.Platform
			prev, ok := targets[entry.Key]
			if !ok && entry.Key != "" {
				return cfg, errors.New("目标引用已失效，请重新加载")
			}
			delete(targets, entry.Key)
			keep(&t.Username, prev.Username)
			keep(&t.Password, prev.Password)
			src.Targets = append(src.Targets, t)
		}
		cfg.Sources = append(cfg.Sources, src)
	}
	return cfg, cfg.ValidateTemplate()
}

func template(cfg *config.Config) {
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
		replace(&cfg.MQTTClients[i].Username, prefix+"USERNAME")
		replace(&cfg.MQTTClients[i].Password, prefix+"PASSWORD")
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
		if source.Composite == nil {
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
		if source.ONVIF.Endpoint != "" {
			replace(&source.ONVIF.Username, prefix+"ONVIF_USERNAME")
			replace(&source.ONVIF.Password, prefix+"ONVIF_PASSWORD")
		}
		for j := range source.Targets {
			target := &source.Targets[j]
			name := fmt.Sprintf("%sGB_%d_", prefix, j+1)
			replace(&target.Username, name+"USERNAME")
			replace(&target.Password, name+"PASSWORD")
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
	if err != nil || !info.Mode().IsRegular() || info.Size() > 2<<20 {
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
	// Even malformed files must never echo a credential-bearing service URI.
	for _, src := range cfg.Sources {
		for _, o := range src.RTSPOutputs {
			if strings.ContainsAny(o.Path, "@?:#") {
				return cfg, "", errors.New("RTSP 读取路径不能包含认证信息或查询参数")
			}
		}
		u, err := url.Parse(src.ONVIF.Endpoint)
		if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return cfg, "", errors.New("请在文件中移除 ONVIF 地址中的认证信息、查询参数和片段")
		}
		for _, target := range src.Targets {
			if strings.ContainsAny(target.Server, "@/?#") {
				return cfg, "", errors.New("SIP 服务器应为主机和端口，请在文件中检查服务器地址")
			}
		}
	}
	return cfg, s.revision(raw), nil
}

func (s *Server) handleDocument(w http.ResponseWriter, path string, input document) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, revision, err := s.read()
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if path == "/api/config" {
		respond(w, 200, mask(old, revision))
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
		if err = s.gateway.Reload(raw); errors.Is(err, app.ErrRestart) {
			fail(w, 422, "监听、资源预算、录像或全局服务设置已变化，请重启网关应用整份配置。")
		} else if err != nil {
			fail(w, 422, "应用失败，网关继续使用原配置。请检查配置字段、环境变量和网关状态。")
		} else {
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
	if path == "/api/validate" {
		respond(w, 200, map[string]bool{"ok": true})
		return
	}
	if path == "/api/preview" {
		respond(w, 200, previewConfig(old, cfg))
		return
	}
	if path == "/api/export" {
		template(&cfg)
	}
	body, err := yaml.Marshal(cfg)
	if err != nil || len(body) > 2<<20 {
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
		if path == "/api/trial" {
			respond(w, 200, map[string]bool{"ok": true})
			return
		}
	}
	if err := s.save(body, revision); err != nil {
		if errors.Is(err, errConflict) {
			fail(w, 409, "磁盘配置已更改，请重新加载")
			return
		}
		fail(w, 500, "无法写入配置，请检查文件与目录权限，或导出脱敏模板")
		return
	}
	respond(w, 200, mask(cfg, s.revision(body)))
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
