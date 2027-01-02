package config

import (
	"fmt"
	"time"
)

const (
	DefaultQueueMaxKiB = 2 * 1024
	DefaultQueueMaxMS  = 500
)

type Config struct {
	VariableNamespaces    VariableScopes  `yaml:"variable_namespaces,omitempty" json:"variable_namespaces,omitempty"`
	VariablePersistence   *bool           `yaml:"variable_persistence,omitempty" json:"variable_persistence,omitempty"`
	AssetVersions         []AssetFamily   `yaml:"asset_versions,omitempty" json:"asset_versions,omitempty"`
	WorkflowSetFile       string          `yaml:"workflow_set_file,omitempty" json:"workflow_set_file,omitempty"`
	WorkflowSet           *WorkflowSet    `yaml:"workflow_set,omitempty" json:"-"`
	Branding              Branding        `yaml:"branding,omitempty" json:"branding"`
	SchemaVersion         int             `yaml:"schema_version,omitempty" json:"schema_version"`
	FilterMaxWorkers      int             `yaml:"filter_max_workers,omitempty" json:"filter_max_workers"`
	FilterCPULimitPercent int             `yaml:"filter_cpu_limit_percent,omitempty" json:"filter_cpu_limit_percent"`
	MemoryLimitMiB        int             `yaml:"memory_limit_mib,omitempty" json:"memory_limit_mib"`
	MaxProcs              int             `yaml:"max_procs,omitempty" json:"max_procs"`
	Webhooks              []WebhookConfig `yaml:"webhooks,omitempty" json:"webhooks,omitempty"`
	Webhook               WebhookConfig   `yaml:"webhook,omitempty" json:"webhook"`
	MQTT                  MQTTConfig      `yaml:"mqtt,omitempty" json:"mqtt"`
	MQTTClients           []MQTTConfig    `yaml:"mqtt_clients,omitempty" json:"mqtt_clients,omitempty"`
	RTSPListen            string          `yaml:"rtsp_listen,omitempty" json:"rtsp_listen"`
	Filters               []Filter        `yaml:"filters,omitempty" json:"filters"`
	DigitalCruises        []DigitalCruise `yaml:"digital_cruises,omitempty" json:"digital_cruises,omitempty"`
	DigitalPresets        []DigitalPreset `yaml:"digital_presets,omitempty" json:"digital_presets,omitempty"`
	SIP                   SIPConfig       `yaml:"sip" json:"sip"`
	Sources               []Source        `yaml:"sources" json:"sources"`
	LogLevel              string          `yaml:"log_level" json:"log_level"`
}

const CurrentSchemaVersion = 1

type WebhookConfig struct {
	ID             string `yaml:"id,omitempty" json:"id,omitempty"`
	WorkflowEvents bool   `yaml:"workflow_events,omitempty" json:"workflow_events,omitempty"`
	Disabled       bool   `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	MaxRetries     int    `yaml:"max_retries,omitempty" json:"max_retries"`
	Endpoint       string `yaml:"endpoint" json:"endpoint"`
	Secret         string `yaml:"secret,omitempty" json:"secret"`
	TimeoutSeconds int    `yaml:"timeout_seconds,omitempty" json:"timeout_seconds"`
	QueueSize      int    `yaml:"queue_size,omitempty" json:"queue_size"`
}

type MQTTDestination struct {
	ID    string `yaml:"id" json:"id"`
	Topic string `yaml:"topic" json:"topic"`
}

type MQTTVariableInput struct {
	ID         string `yaml:"id" json:"id"`
	Namespace  string `yaml:"namespace" json:"namespace"`
	Key        string `yaml:"key" json:"key"`
	Type       string `yaml:"type" json:"type"`
	TTLSeconds int64  `yaml:"ttl_seconds" json:"ttl_seconds"`
}

type MQTTConfig struct {
	VariableInputs     []MQTTVariableInput `yaml:"variable_inputs,omitempty" json:"variable_inputs,omitempty"`
	WorkflowPublish    []MQTTDestination   `yaml:"workflow_publish,omitempty" json:"workflow_publish,omitempty"`
	GBPlaybackTriggers bool                `yaml:"gb_playback_triggers,omitempty" json:"gb_playback_triggers,omitempty"`
	PublishTriggers    bool                `yaml:"publish_triggers,omitempty" json:"publish_triggers,omitempty"`
	PublishOnly        bool                `yaml:"publish_only,omitempty" json:"publish_only,omitempty"`
	Disabled           bool                `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	WorkflowAccount    string              `yaml:"workflow_account,omitempty" json:"workflow_account,omitempty"`
	WorkflowIDs        []string            `yaml:"workflow_ids,omitempty" json:"workflow_ids,omitempty"`
	WorkflowRate       int                 `yaml:"workflow_rate,omitempty" json:"workflow_rate,omitempty"`
	RecordingTriggers  bool                `yaml:"recording_triggers,omitempty" json:"recording_triggers,omitempty"`
	SceneTriggers      bool                `yaml:"scene_triggers,omitempty" json:"scene_triggers,omitempty"`
	Broker             string              `yaml:"broker" json:"broker"`
	ClientID           string              `yaml:"client_id" json:"client_id"`
	Username           string              `yaml:"username,omitempty" json:"username"`
	Password           string              `yaml:"password,omitempty" json:"password"`
	TopicPrefix        string              `yaml:"topic_prefix,omitempty" json:"topic_prefix"`
	KeepAliveSeconds   int                 `yaml:"keepalive_seconds,omitempty" json:"keepalive_seconds"`
}

type SIPConfig struct {
	ListenAddress string `yaml:"listen_address" json:"listen_address"`
	AdvertisedIP  string `yaml:"advertised_ip,omitempty" json:"advertised_ip"`
	RTPListenIP   string `yaml:"rtp_listen_ip,omitempty" json:"rtp_listen_ip"`
	RTPPortMin    int    `yaml:"rtp_port_min" json:"rtp_port_min"`
	RTPPortMax    int    `yaml:"rtp_port_max" json:"rtp_port_max"`
}

type Source struct {
	Disabled         bool             `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	VirtualChannels  []VirtualChannel `yaml:"virtual_channels,omitempty" json:"virtual_channels,omitempty"`
	VirtualSource    *VirtualSource   `yaml:"virtual_source,omitempty" json:"virtual_source,omitempty"`
	Composite        *Composite       `yaml:"composite,omitempty" json:"composite,omitempty"`
	BackupURL        string           `yaml:"backup_url,omitempty" json:"backup_url"`
	RTSPOutputs      []RTSPOutput     `yaml:"rtsp_outputs,omitempty" json:"rtsp_outputs"`
	SRTOutputs       []SRTOutput      `yaml:"srt_outputs,omitempty" json:"srt_outputs"`
	WHIPOutputs      []WHIPOutput     `yaml:"whip_outputs,omitempty" json:"whip_outputs"`
	Recording        RecordingConfig  `yaml:"recording,omitempty" json:"recording"`
	History          HistoryConfig    `yaml:"history,omitempty" json:"history,omitempty"`
	ID               string           `yaml:"id" json:"id"`
	URL              string           `yaml:"url,omitempty" json:"url"`
	RTSPTransport    string           `yaml:"rtsp_transport" json:"rtsp_transport"`
	RTSPListenIP     string           `yaml:"rtsp_listen_ip,omitempty" json:"rtsp_listen_ip"`
	KeyframeRequest  string           `yaml:"keyframe_request,omitempty" json:"keyframe_request"`
	ReadTimeoutSecs  int              `yaml:"read_timeout_seconds" json:"read_timeout_seconds"`
	PrimaryProbeSecs int              `yaml:"primary_probe_seconds,omitempty" json:"primary_probe_seconds"`
	OnDemand         bool             `yaml:"on_demand,omitempty" json:"on_demand"`
	IdleTimeoutSecs  int              `yaml:"idle_timeout_seconds" json:"idle_timeout_seconds"`
	QueueSize        int              `yaml:"queue_size" json:"queue_size"`
	QueueMaxKiB      int              `yaml:"queue_max_kib,omitempty" json:"queue_max_kib"`
	QueueMaxMS       int              `yaml:"queue_max_ms,omitempty" json:"queue_max_ms"`
	MaxSessions      int              `yaml:"max_sessions,omitempty" json:"max_sessions"`
	PSMuxRateKbps    int              `yaml:"ps_mux_rate_kbps,omitempty" json:"ps_mux_rate_kbps"`
	Reconnect        ReconnectConfig  `yaml:"reconnect" json:"reconnect"`
	ONVIF            ONVIFConfig      `yaml:"onvif,omitempty" json:"onvif"`
	Targets          []Platform       `yaml:"targets" json:"targets"`
}

// VirtualChannel describes one bounded crop of a source. It reuses the
// source's RTSP input and creates a normal filter variant only when subscribed.
// Coordinates are pixels in the source picture. Output dimensions are optional
// and are applied after the crop.
type VirtualChannel struct {
	Disabled     bool            `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	Recording    RecordingConfig `yaml:"recording,omitempty" json:"recording"`
	ID           string          `yaml:"id" json:"id"`
	Name         string          `yaml:"name,omitempty" json:"name,omitempty"`
	ChannelID    string          `yaml:"channel_id,omitempty" json:"channel_id,omitempty"`
	X            int             `yaml:"x" json:"x"`
	Y            int             `yaml:"y" json:"y"`
	Width        int             `yaml:"width" json:"width"`
	Height       int             `yaml:"height" json:"height"`
	OutputWidth  int             `yaml:"output_width,omitempty" json:"output_width,omitempty"`
	OutputHeight int             `yaml:"output_height,omitempty" json:"output_height,omitempty"`
	Filter       string          `yaml:"filter,omitempty" json:"filter,omitempty"`
	RTSPOutputs  []RTSPOutput    `yaml:"rtsp_outputs,omitempty" json:"rtsp_outputs,omitempty"`
	Targets      []Platform      `yaml:"targets,omitempty" json:"targets,omitempty"`
}

// FilterSpec applies the crop first and scales the final picture after layers.
func (c VirtualChannel) FilterSpec(sourceID string, base Filter) Filter {
	base.ID = fmt.Sprintf("virtual-%s-%s", sourceID, c.ID)
	base.Layers = append([]FilterLayer{{Type: "crop", X: c.X, Y: c.Y, Width: c.Width, Height: c.Height}}, base.Layers...)
	if c.OutputWidth != 0 {
		base.Width = c.OutputWidth
	}
	if c.OutputHeight != 0 {
		base.Height = c.OutputHeight
	}
	return base
}

type SRTOutput struct {
	ID       string `yaml:"id,omitempty" json:"id,omitempty"`
	Disabled bool   `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	URL      string `yaml:"url" json:"url"`
	Filter   string `yaml:"filter,omitempty" json:"filter"`
}

type WHIPOutput struct {
	ID       string `yaml:"id,omitempty" json:"id,omitempty"`
	Disabled bool   `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	URL      string `yaml:"url" json:"url"`
	Filter   string `yaml:"filter,omitempty" json:"filter"`
}

type ONVIFConfig struct {
	Endpoint           string  `yaml:"endpoint" json:"endpoint"`
	WebControl         bool    `yaml:"web_control,omitempty" json:"web_control,omitempty"`
	Username           string  `yaml:"username" json:"username"`
	Password           string  `yaml:"password" json:"password"`
	ProfileToken       string  `yaml:"profile_token,omitempty" json:"profile_token"`
	RequestTimeoutSecs int     `yaml:"request_timeout_seconds" json:"request_timeout_seconds"`
	WatchdogSecs       int     `yaml:"move_watchdog_seconds" json:"move_watchdog_seconds"`
	SpeedScale         float64 `yaml:"speed_scale" json:"speed_scale"`
}

type ReconnectConfig struct {
	MinDelay time.Duration `yaml:"-" json:"-"`
	MaxDelay time.Duration `yaml:"-" json:"-"`
	MinSecs  int           `yaml:"min_seconds" json:"min_seconds"`
	MaxSecs  int           `yaml:"max_seconds" json:"max_seconds"`
}

type Platform struct {
	Disabled         bool      `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	PlaybackPaused   bool      `yaml:"playback_paused,omitempty" json:"playback_paused,omitempty"`
	VirtualChannels  []string  `yaml:"virtual_channels,omitempty" json:"virtual_channels,omitempty"`
	Filter           string    `yaml:"filter,omitempty" json:"filter"`
	ID               string    `yaml:"id" json:"id"`
	Server           string    `yaml:"server" json:"server"`
	MediaIPs         []string  `yaml:"media_ips,omitempty" json:"media_ips"`
	ServerID         string    `yaml:"server_id" json:"server_id"`
	Domain           string    `yaml:"domain" json:"domain"`
	DeviceID         string    `yaml:"device_id" json:"device_id"`
	ChannelID        string    `yaml:"channel_id" json:"channel_id"`
	Name             string    `yaml:"name,omitempty" json:"name"`
	Username         string    `yaml:"username" json:"username"`
	Password         string    `yaml:"password" json:"password"`
	RegistrationID   string    `yaml:"registration_id,omitempty" json:"registration_id"`
	RegisterExpires  int       `yaml:"register_expires_seconds" json:"register_expires_seconds"`
	KeepaliveSeconds int       `yaml:"keepalive_seconds" json:"keepalive_seconds"`
	StreamMode       string    `yaml:"stream_mode,omitempty" json:"stream_mode"`
	Schedule         *Schedule `yaml:"schedule,omitempty" json:"schedule,omitempty"`
}

// Schedule defines the local daily window in which a GB target is registered
// and available for playback. A nil schedule leaves the target always active.
type Schedule struct {
	TimeZone     string   `yaml:"time_zone" json:"time_zone"`
	Start        string   `yaml:"start" json:"start"`
	End          string   `yaml:"end" json:"end"`
	Days         []string `yaml:"days" json:"days"`
	IncludeDates []string `yaml:"include_dates,omitempty" json:"include_dates,omitempty"`
	ExcludeDates []string `yaml:"exclude_dates,omitempty" json:"exclude_dates,omitempty"`
}

func (p Platform) RegistrationUser() string {
	if p.RegistrationID != "" {
		return p.RegistrationID
	}
	return p.DeviceID
}
