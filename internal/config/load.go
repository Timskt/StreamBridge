package config

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

var environmentReference = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read configuration: %w", err)
	}
	return Parse(data)
}

// Parse uses one immutable revision for validation and activation.
func Parse(data []byte) (*Config, error) {
	cfg, err := ParseTemplate(data)
	if err != nil {
		return nil, err
	}
	if err := cfg.expandEnvironment(); err != nil {
		return nil, err
	}
	cfg.applyDefaults()
	return &cfg, nil
}

// ParseTemplate strictly decodes one supported YAML document, preserving
// references and omitted fields for the editor and offline migration.
func ParseTemplate(data []byte) (Config, error) {
	var cfg Config
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if decoder.Decode(&cfg) != nil || decoder.Decode(new(any)) != io.EOF {
		return Config{}, fmt.Errorf("parse configuration: invalid YAML")
	}
	if cfg.SchemaVersion < 0 || cfg.SchemaVersion > CurrentSchemaVersion {
		return Config{}, fmt.Errorf("unsupported configuration schema version %d", cfg.SchemaVersion)
	}
	return cfg, nil
}

func (c *Config) expandEnvironment() error {
	var missing string
	expand := func(value string) string {
		return environmentReference.ReplaceAllStringFunc(value, func(reference string) string {
			name := reference[2 : len(reference)-1]
			value, ok := os.LookupEnv(name)
			if !ok && missing == "" {
				missing = name
			}
			return value
		})
	}
	for i := range c.Sources {
		source := &c.Sources[i]
		source.URL = expand(source.URL)
		source.BackupURL = expand(source.BackupURL)
		source.Recording.Directory = expand(source.Recording.Directory)
		for j := range source.RTSPOutputs {
			o := &source.RTSPOutputs[j]
			o.Username = expand(o.Username)
			o.Password = expand(o.Password)
			o.PublishURL = expand(o.PublishURL)
		}
		for j := range source.SRTOutputs {
			source.SRTOutputs[j].URL = expand(source.SRTOutputs[j].URL)
		}
		for j := range source.WHIPOutputs {
			source.WHIPOutputs[j].URL = expand(source.WHIPOutputs[j].URL)
		}
		source.ONVIF.Username = expand(source.ONVIF.Username)
		source.ONVIF.Password = expand(source.ONVIF.Password)
		for j := range source.Targets {
			target := &source.Targets[j]
			target.Username = expand(target.Username)
			target.Password = expand(target.Password)
		}
		for j := range source.VirtualChannels {
			channel := &source.VirtualChannels[j]
			channel.Recording.Directory = expand(channel.Recording.Directory)
			for k := range channel.RTSPOutputs {
				o := &channel.RTSPOutputs[k]
				o.Username = expand(o.Username)
				o.Password = expand(o.Password)
				o.PublishURL = expand(o.PublishURL)
			}
			for k := range channel.Targets {
				t := &channel.Targets[k]
				t.Username = expand(t.Username)
				t.Password = expand(t.Password)
			}
		}
	}
	c.MQTT.Broker = expand(c.MQTT.Broker)
	c.MQTT.Username = expand(c.MQTT.Username)
	c.MQTT.Password = expand(c.MQTT.Password)
	for i := range c.MQTTClients {
		c.MQTTClients[i].Broker = expand(c.MQTTClients[i].Broker)
		c.MQTTClients[i].Username = expand(c.MQTTClients[i].Username)
		c.MQTTClients[i].Password = expand(c.MQTTClients[i].Password)
	}
	c.Webhook.Endpoint = expand(c.Webhook.Endpoint)
	c.Webhook.Secret = expand(c.Webhook.Secret)
	for i := range c.Webhooks {
		c.Webhooks[i].Endpoint = expand(c.Webhooks[i].Endpoint)
		c.Webhooks[i].Secret = expand(c.Webhooks[i].Secret)
	}
	if missing != "" {
		return fmt.Errorf("required environment variable %s is unset", missing)
	}
	return nil
}

// ValidateTemplate checks the unexpanded file, including the same defaults
// and cross-target constraints used by Load. The editor does not need access
// to the service's environment and never writes resolved values back.
func (c Config) ValidateTemplate() error {
	if c.SchemaVersion < 0 || c.SchemaVersion > CurrentSchemaVersion {
		return fmt.Errorf("unsupported configuration schema version %d", c.SchemaVersion)
	}
	if IsReference(c.MQTT.Broker) {
		c.MQTT.Broker = "tcp://mqtt.invalid"
	} else {
		c.MQTT.Broker = environmentReference.ReplaceAllString(c.MQTT.Broker, "1")
	}
	c.MQTT.Username = environmentReference.ReplaceAllString(c.MQTT.Username, "user")
	c.MQTT.Password = environmentReference.ReplaceAllString(c.MQTT.Password, "password")
	c.MQTTClients = slices.Clone(c.MQTTClients)
	for i := range c.MQTTClients {
		client := &c.MQTTClients[i]
		if IsReference(client.Broker) {
			client.Broker = "tcp://mqtt.invalid"
		} else {
			client.Broker = environmentReference.ReplaceAllString(client.Broker, "1")
		}
		client.Username = environmentReference.ReplaceAllString(client.Username, "user")
		client.Password = environmentReference.ReplaceAllString(client.Password, "password")
	}
	standInHook := func(h *WebhookConfig) {
		if IsReference(h.Endpoint) {
			h.Endpoint = "https://webhook.invalid/" + h.Endpoint[2:len(h.Endpoint)-1]
		} else {
			raw := h.Endpoint
			h.Endpoint = environmentReference.ReplaceAllString(raw, "1")
			if raw != h.Endpoint && len(c.Webhooks) != 0 {
				// Distinct templates can differ only in the substituted port or query.
				h.Endpoint += "?template=" + url.QueryEscape(raw)
			}
		}
		h.Secret = environmentReference.ReplaceAllString(h.Secret, "secret")
	}
	standInHook(&c.Webhook)
	c.Webhooks = slices.Clone(c.Webhooks)
	for i := range c.Webhooks {
		standInHook(&c.Webhooks[i])
	}
	c.Sources = slices.Clone(c.Sources)
	standIn := func(value string) string {
		// A reference may occupy the port within a larger RTSP URL.
		return environmentReference.ReplaceAllString(value, "1")
	}
	address := func(value, path string) string {
		if IsReference(value) {
			return "rtsp://camera.invalid/" + path + "/" + value[2:len(value)-1]
		}
		placeholder := standIn(value)
		if placeholder != value && path == "publish" {
			// Distinguish endpoint templates even if a variable represents
			// only a port. Validate resolved identities again at startup.
			return placeholder + "/" + fmt.Sprintf("%x", []byte(value))
		}
		return placeholder
	}
	for i := range c.Sources {
		s := &c.Sources[i]
		// A POSIX path is not absolute on Windows. Use a native stand-in
		// only when the variable supplies the root of the recording path.
		s.Recording.Directory = recordingDirectoryTemplate(s.Recording.Directory, standIn)
		s.URL = address(s.URL, "main")
		s.BackupURL = address(s.BackupURL, "backup")
		s.RTSPOutputs = slices.Clone(s.RTSPOutputs)
		for j := range s.RTSPOutputs {
			o := &s.RTSPOutputs[j]
			o.PublishURL = address(o.PublishURL, "publish")
			o.Username = standIn(o.Username)
			o.Password = standIn(o.Password)
		}
		s.SRTOutputs = slices.Clone(s.SRTOutputs)
		for j := range s.SRTOutputs {
			s.SRTOutputs[j].URL = srtTemplateURL(s.SRTOutputs[j].URL, standIn, fmt.Sprintf("source-%d-output-%d", i+1, j+1))
		}
		s.WHIPOutputs = slices.Clone(s.WHIPOutputs)
		for j := range s.WHIPOutputs {
			s.WHIPOutputs[j].URL = whipTemplateURL(s.WHIPOutputs[j].URL, standIn, fmt.Sprintf("source-%d-output-%d", i+1, j+1))
		}
		s.Targets = slices.Clone(s.Targets)
		for j := range s.Targets {
			s.Targets[j].Username = standIn(s.Targets[j].Username)
		}
		s.VirtualChannels = slices.Clone(s.VirtualChannels)
		for j := range s.VirtualChannels {
			channel := &s.VirtualChannels[j]
			channel.Recording.Directory = recordingDirectoryTemplate(channel.Recording.Directory, standIn)
			channel.Targets = slices.Clone(channel.Targets)
			for k := range channel.Targets {
				channel.Targets[k].Username = standIn(channel.Targets[k].Username)
			}
			channel.RTSPOutputs = slices.Clone(channel.RTSPOutputs)
			for k := range channel.RTSPOutputs {
				o := &channel.RTSPOutputs[k]
				o.PublishURL = address(o.PublishURL, "publish")
				o.Username = standIn(o.Username)
				o.Password = standIn(o.Password)
			}
		}
	}
	c.applyDefaults()
	return c.Validate()
}

func recordingDirectoryTemplate(dir string, standIn func(string) string) string {
	if root := environmentReference.FindString(dir); root != "" && strings.HasPrefix(dir, root) {
		dir = filepath.Join(os.TempDir(), "streambridge-recordings") + dir[len(root):]
	}
	return standIn(dir)
}

func srtTemplateURL(value string, standIn func(string) string, identity string) string {
	hasReferences := environmentReference.MatchString(value)
	if IsReference(value) {
		return "srt://127.0.0.1:9000?template=" + url.QueryEscape(identity)
	}
	result := standIn(value)
	original, err := url.Parse(value)
	if err != nil || !hasReferences {
		return result
	}
	u, err := url.Parse(result)
	if err != nil {
		return result
	}
	query := u.Query()
	if environmentReference.MatchString(original.Query().Get("passphrase")) {
		query.Set("passphrase", "template-passphrase")
	}
	query.Set("template", identity)
	u.RawQuery = query.Encode()
	return u.String()
}

func whipTemplateURL(value string, standIn func(string) string, identity string) string {
	if IsReference(value) {
		return "https://whip.invalid/ingest?streambridge_template=" + url.QueryEscape(identity)
	}
	result := standIn(value)
	if !environmentReference.MatchString(value) {
		return result
	}
	u, err := url.Parse(result)
	if err != nil {
		return result
	}
	query := u.Query()
	query.Set("streambridge_template", identity)
	u.RawQuery = query.Encode()
	return u.String()
}

func IsReference(value string) bool {
	return value != "" && environmentReference.FindString(value) == value
}

// WithDefaults normalizes the editor's two revisions for comparison without
// expanding any environment variables or mutating the raw document.
func (c Config) WithDefaults() Config {
	c.Webhooks = slices.Clone(c.Webhooks)
	c.MQTTClients = slices.Clone(c.MQTTClients)
	c.Sources = slices.Clone(c.Sources)
	for i := range c.Sources {
		s := &c.Sources[i]
		s.Targets = slices.Clone(s.Targets)
		s.VirtualChannels = slices.Clone(s.VirtualChannels)
		for j := range s.VirtualChannels {
			s.VirtualChannels[j].Targets = slices.Clone(s.VirtualChannels[j].Targets)
		}
	}
	c.applyDefaults()
	return c
}

func (c *Config) applyDefaults() {
	c.Webhook.applyDefaults()
	for i := range c.Webhooks {
		c.Webhooks[i].applyDefaults()
	}
	if c.SchemaVersion == 0 {
		c.SchemaVersion = CurrentSchemaVersion
	}
	if c.MQTT.Broker != "" {
		if c.MQTT.TopicPrefix == "" {
			c.MQTT.TopicPrefix = "streambridge"
		}
		if c.MQTT.KeepAliveSeconds == 0 {
			c.MQTT.KeepAliveSeconds = 30
		}
	}
	for i := range c.MQTTClients {
		if c.MQTTClients[i].TopicPrefix == "" {
			c.MQTTClients[i].TopicPrefix = "streambridge"
		}
		if c.MQTTClients[i].KeepAliveSeconds == 0 {
			c.MQTTClients[i].KeepAliveSeconds = 30
		}
	}
	if c.SIP.ListenAddress == "" {
		c.SIP.ListenAddress = "0.0.0.0:5060"
	}
	if c.SIP.RTPPortMin == 0 {
		c.SIP.RTPPortMin = 30000
	}
	if c.SIP.RTPPortMax == 0 {
		c.SIP.RTPPortMax = 30100
	}
	if c.LogLevel == "" {
		c.LogLevel = "info"
	}
	for i := range c.Sources {
		s := &c.Sources[i]
		if s.Composite != nil {
			composite := s.Composite.WithDefaults()
			s.Composite = &composite
		}
		if s.Composite != nil || !s.hasOutput() || s.onlyVirtualChannels() {
			// A camera used only by composites follows their viewer demand.
			s.OnDemand = true
		}
		for _, o := range s.RTSPOutputs {
			if o.Path != "" && c.RTSPListen == "" {
				c.RTSPListen = "127.0.0.1:8554"
			}
		}
		if s.RTSPTransport == "" {
			s.RTSPTransport = "auto"
		}
		if s.KeyframeRequest == "" {
			s.KeyframeRequest = "off"
		}
		if s.ReadTimeoutSecs == 0 {
			s.ReadTimeoutSecs = 10
		}
		if s.BackupURL != "" && s.PrimaryProbeSecs == 0 {
			s.PrimaryProbeSecs = 30
		}
		if s.IdleTimeoutSecs == 0 {
			s.IdleTimeoutSecs = 10
		}
		if s.QueueSize == 0 {
			s.QueueSize = 64
		}
		if s.QueueMaxKiB == 0 {
			s.QueueMaxKiB = DefaultQueueMaxKiB
		}
		if s.QueueMaxMS == 0 {
			s.QueueMaxMS = DefaultQueueMaxMS
		}
		if s.Reconnect.MinSecs == 0 {
			s.Reconnect.MinSecs = 2
		}
		if s.Reconnect.MaxSecs == 0 {
			s.Reconnect.MaxSecs = 30
		}
		s.Recording.applyDefaults()
		s.Reconnect.MinDelay = time.Duration(s.Reconnect.MinSecs) * time.Second
		s.Reconnect.MaxDelay = time.Duration(s.Reconnect.MaxSecs) * time.Second
		if s.ONVIF.Endpoint != "" {
			if s.ONVIF.RequestTimeoutSecs == 0 {
				s.ONVIF.RequestTimeoutSecs = 5
			}
			if s.ONVIF.WatchdogSecs == 0 {
				s.ONVIF.WatchdogSecs = 2
			}
			if s.ONVIF.SpeedScale == 0 {
				s.ONVIF.SpeedScale = 0.5
			}
		}
		for j := range s.Targets {
			s.Targets[j].applyDefaults()
		}
		for j := range s.VirtualChannels {
			channel := &s.VirtualChannels[j]
			channel.Recording.applyDefaults()
			if c.RTSPListen == "" && slices.ContainsFunc(channel.RTSPOutputs, func(o RTSPOutput) bool { return o.Path != "" }) {
				c.RTSPListen = "127.0.0.1:8554"
			}
			for k := range channel.Targets {
				t := &channel.Targets[k]
				if t.ChannelID == "" {
					t.ChannelID = channel.ChannelID
				}
				if t.Name == "" {
					t.Name = channel.Name
				}
				t.applyDefaults()
			}
		}
	}
}

func (t *Platform) applyDefaults() {
	t.RegistrationID = t.RegistrationUser()
	if t.StreamMode == "" {
		t.StreamMode = "auto"
	}
	if t.RegisterExpires == 0 {
		t.RegisterExpires = 3600
	}
	if t.KeepaliveSeconds == 0 {
		t.KeepaliveSeconds = 60
	}
	if t.Name == "" {
		t.Name = t.ChannelID
	}
}
