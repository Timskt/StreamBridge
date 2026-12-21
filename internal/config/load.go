package config

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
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
	var cfg Config
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if decoder.Decode(&cfg) != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("parse configuration: invalid YAML")
	}
	if err := cfg.expandEnvironment(); err != nil {
		return nil, err
	}
	cfg.applyDefaults()
	if cfg.SchemaVersion < 0 || cfg.SchemaVersion > CurrentSchemaVersion {
		return nil, fmt.Errorf("unsupported configuration schema version %d", cfg.SchemaVersion)
	}
	if cfg.SchemaVersion == 0 {
		cfg.SchemaVersion = CurrentSchemaVersion
	}
	return &cfg, nil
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
		for j := range source.RTSPOutputs {
			o := &source.RTSPOutputs[j]
			o.Username = expand(o.Username)
			o.Password = expand(o.Password)
			o.PublishURL = expand(o.PublishURL)
		}
		source.ONVIF.Username = expand(source.ONVIF.Username)
		source.ONVIF.Password = expand(source.ONVIF.Password)
		for j := range source.Targets {
			target := &source.Targets[j]
			target.Username = expand(target.Username)
			target.Password = expand(target.Password)
		}
	}
	c.MQTT.Broker = expand(c.MQTT.Broker)
	c.MQTT.Username = expand(c.MQTT.Username)
	c.MQTT.Password = expand(c.MQTT.Password)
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
	c.MQTT.Broker = environmentReference.ReplaceAllString(c.MQTT.Broker, "tcp://mqtt.invalid")
	c.MQTT.Username = environmentReference.ReplaceAllString(c.MQTT.Username, "user")
	c.MQTT.Password = environmentReference.ReplaceAllString(c.MQTT.Password, "password")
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
		s.URL = address(s.URL, "main")
		s.BackupURL = address(s.BackupURL, "backup")
		s.RTSPOutputs = slices.Clone(s.RTSPOutputs)
		for j := range s.RTSPOutputs {
			o := &s.RTSPOutputs[j]
			o.PublishURL = address(o.PublishURL, "publish")
			o.Username = standIn(o.Username)
			o.Password = standIn(o.Password)
		}
		s.Targets = slices.Clone(s.Targets)
		for j := range s.Targets {
			s.Targets[j].Username = standIn(s.Targets[j].Username)
		}
	}
	c.applyDefaults()
	return c.Validate()
}

func IsReference(value string) bool {
	return value != "" && environmentReference.FindString(value) == value
}

func (c *Config) applyDefaults() {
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
		if s.IdleTimeoutSecs == 0 {
			s.IdleTimeoutSecs = 10
		}
		if s.QueueSize == 0 {
			s.QueueSize = 64
		}
		if s.Reconnect.MinSecs == 0 {
			s.Reconnect.MinSecs = 2
		}
		if s.Reconnect.MaxSecs == 0 {
			s.Reconnect.MaxSecs = 30
		}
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
			t := &s.Targets[j]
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
	}
}
