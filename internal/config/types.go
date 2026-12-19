package config

import "time"

type Config struct {
	SIP      SIPConfig `yaml:"sip"`
	Sources  []Source  `yaml:"sources"`
	LogLevel string    `yaml:"log_level"`
}

type SIPConfig struct {
	ListenAddress string `yaml:"listen_address"`
	AdvertisedIP  string `yaml:"advertised_ip"`
	RTPListenIP   string `yaml:"rtp_listen_ip"`
	RTPPortMin    int    `yaml:"rtp_port_min"`
	RTPPortMax    int    `yaml:"rtp_port_max"`
}

type Source struct {
	ID            string          `yaml:"id"`
	URL           string          `yaml:"url"`
	RTSPTransport string          `yaml:"rtsp_transport"`
	Reconnect     ReconnectConfig `yaml:"reconnect"`
	ONVIF         ONVIFConfig     `yaml:"onvif"`
	Targets       []Platform      `yaml:"targets"`
}

type ONVIFConfig struct {
	Endpoint           string  `yaml:"endpoint"`
	Username           string  `yaml:"username"`
	Password           string  `yaml:"password"`
	ProfileToken       string  `yaml:"profile_token"`
	RequestTimeoutSecs int     `yaml:"request_timeout_seconds"`
	WatchdogSecs       int     `yaml:"move_watchdog_seconds"`
	SpeedScale         float64 `yaml:"speed_scale"`
}

type ReconnectConfig struct {
	MinDelay time.Duration `yaml:"-"`
	MaxDelay time.Duration `yaml:"-"`
	MinSecs  int           `yaml:"min_seconds"`
	MaxSecs  int           `yaml:"max_seconds"`
}

type Platform struct {
	ID               string   `yaml:"id"`
	Server           string   `yaml:"server"`
	MediaIPs         []string `yaml:"media_ips"`
	ServerID         string   `yaml:"server_id"`
	Domain           string   `yaml:"domain"`
	DeviceID         string   `yaml:"device_id"`
	ChannelID        string   `yaml:"channel_id"`
	Name             string   `yaml:"name"`
	Username         string   `yaml:"username"`
	Password         string   `yaml:"password"`
	RegistrationID   string   `yaml:"registration_id"`
	RegisterExpires  int      `yaml:"register_expires_seconds"`
	KeepaliveSeconds int      `yaml:"keepalive_seconds"`
	StreamMode       string   `yaml:"stream_mode"`
}

func (p Platform) RegistrationUser() string {
	if p.RegistrationID != "" {
		return p.RegistrationID
	}
	return p.DeviceID
}
