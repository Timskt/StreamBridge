package config

import (
	"fmt"
	"math"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var safeSIPToken = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func mqttClientKey(client MQTTConfig) string {
	broker, err := url.Parse(client.Broker)
	if err != nil {
		return client.Broker + "\x00" + client.ClientID
	}
	port := broker.Port()
	if port == "" {
		switch strings.ToLower(broker.Scheme) {
		case "mqtt", "tcp":
			port = "1883"
		case "mqtts", "ssl":
			port = "8883"
		case "ws":
			port = "80"
		case "wss":
			port = "443"
		}
	}
	scheme := strings.ToLower(broker.Scheme)
	switch scheme {
	case "mqtt":
		scheme = "tcp"
	case "ssl":
		scheme = "mqtts"
	}
	endpoint := scheme + "\x00" + strings.ToLower(broker.Hostname()) + "\x00" + port
	if scheme == "ws" || scheme == "wss" {
		endpoint += "\x00" + broker.EscapedPath() + "\x00" + broker.RawQuery
	}
	return endpoint + "\x00" + client.ClientID
}

func (c *Config) HasGB() bool {
	for _, s := range c.Sources {
		if len(s.Targets) > 0 {
			return true
		}
		for _, channel := range s.VirtualChannels {
			if len(channel.Targets) > 0 {
				return true
			}
		}
	}
	return false
}

func (c *Config) validateSIP() error {
	listenHost, port, err := net.SplitHostPort(c.SIP.ListenAddress)
	if err != nil || !validPort(port) || !validNetworkHost(listenHost) {
		return fmt.Errorf("sip.listen_address must be host:port with a valid UDP port")
	}
	advertised := c.SIP.AdvertisedIP
	if advertised == "" {
		advertised = listenHost
	}
	ip := net.ParseIP(advertised).To4()
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.Equal(net.IPv4bcast) {
		return fmt.Errorf("sip.advertised_ip is required and must be a unicast IPv4 address when the listener cannot supply one")
	}
	if c.SIP.RTPListenIP != "" && (net.ParseIP(c.SIP.RTPListenIP) == nil || net.ParseIP(c.SIP.RTPListenIP).To4() == nil) {
		return fmt.Errorf("sip.rtp_listen_ip must be an IPv4 address or wildcard")
	}
	if c.SIP.RTPPortMin < 1024 || c.SIP.RTPPortMax > 65535 || c.SIP.RTPPortMin > c.SIP.RTPPortMax {
		return fmt.Errorf("sip RTP port range must satisfy 1024 <= min <= max <= 65535")
	}
	return nil
}

func (c *Config) Validate() error {
	if err := c.validateVariableNamespaces(); err != nil {
		return err
	}
	if err := c.ValidateAssetVersions(); err != nil {
		return err
	}
	if err := c.validateWorkflowDeployment(); err != nil {
		return err
	}
	if err := c.Branding.Validate(); err != nil {
		return err
	}
	if len(c.Sources) == 0 {
		return fmt.Errorf("at least one source is required")
	}
	if c.FilterMaxWorkers < 0 || c.FilterMaxWorkers > 256 {
		return fmt.Errorf("filter_max_workers must be 0-256, with 0 meaning unlimited")
	}
	if c.FilterCPULimitPercent < 0 || c.FilterCPULimitPercent > 100 {
		return fmt.Errorf("filter_cpu_limit_percent must be 0-100, with 0 disabling CPU admission control")
	}
	if c.MemoryLimitMiB != 0 && (c.MemoryLimitMiB < 32 || c.MemoryLimitMiB > 1<<20) {
		return fmt.Errorf("memory_limit_mib must be 0 or 32-1048576")
	}
	if c.MaxProcs < 0 || c.MaxProcs > 256 {
		return fmt.Errorf("max_procs must be 0-256, with 0 using Go's runtime default")
	}
	if c.HasGB() {
		if err := c.validateSIP(); err != nil {
			return err
		}
	}
	filters := map[string]bool{"": true}
	filterSpecs := make(map[string]Filter, len(c.Filters))
	variableAssets := make(map[string]string)
	if c.MQTT.Broker != "" || c.MQTT.RecordingTriggers || c.MQTT.SceneTriggers || c.MQTT.HasWorkflowRoutes() {
		if err := c.validateMQTTEntry(c.MQTT); err != nil {
			return err
		}
	}
	if len(c.MQTTClients) > 8 {
		return fmt.Errorf("mqtt_clients supports at most 8 clients")
	}
	mqttIDs := make(map[string]struct{}, len(c.MQTTClients)+1)
	if c.MQTT.Enabled() {
		mqttIDs[mqttClientKey(c.MQTT)] = struct{}{}
	}
	for index, client := range c.MQTTClients {
		if err := c.validateMQTTEntry(client); err != nil {
			return fmt.Errorf("mqtt_clients[%d]: %w", index, err)
		}
		if !client.Enabled() {
			continue
		}
		key := mqttClientKey(client)
		if _, exists := mqttIDs[key]; exists {
			return fmt.Errorf("mqtt_clients[%d]: client_id must be unique per broker", index)
		}
		mqttIDs[key] = struct{}{}
	}
	if err := c.validateMQTTOutputRoutes(); err != nil {
		return err
	}
	if len(c.Webhooks) > 8 || len(c.Webhooks) == 8 && c.Webhook.Endpoint != "" {
		return fmt.Errorf("at most 8 webhook receivers are allowed")
	}
	if c.Webhook.Endpoint != "" || c.Webhook.ID != "" || c.Webhook.WorkflowEvents {
		if err := validateWebhookEntry(c.Webhook, len(c.Webhooks) != 0); err != nil {
			return err
		}
	}
	for i, receiver := range c.Webhooks {
		if err := validateWebhookEntry(receiver, true); err != nil {
			return fmt.Errorf("webhooks[%d]: %w", i, err)
		}
		if receiver.ID != "" && (receiver.ID == c.Webhook.ID || slices.ContainsFunc(c.Webhooks[:i], func(prior WebhookConfig) bool {
			return prior.ID == receiver.ID
		})) {
			return fmt.Errorf("webhooks[%d]: duplicate receiver ID", i)
		}
		if !receiver.Enabled() {
			continue
		}
		if c.Webhook.Enabled() && receiver.Endpoint == c.Webhook.Endpoint {
			return fmt.Errorf("webhooks[%d]: duplicate endpoint", i)
		}
		for _, prior := range c.Webhooks[:i] {
			if prior.Enabled() && receiver.Endpoint == prior.Endpoint {
				return fmt.Errorf("webhooks[%d]: duplicate endpoint", i)
			}
		}
	}
	for _, f := range c.Filters {
		if err := ValidateFilter(f); err != nil {
			return err
		}
		if filters[f.ID] {
			return fmt.Errorf("duplicate filter id %q", f.ID)
		}
		filters[f.ID] = true
		filterSpecs[f.ID] = f
		for _, layer := range f.AllLayers() {
			if layer.Widget != nil && !c.VariableNamespaces.includesBinding(layer.Widget.Variable) ||
				layer.Data != nil && !c.VariableNamespaces.includesBinding(layer.Data.Variable) {
				return errUnknownVariableScope
			}
			if layer.Data == nil || layer.Data.Variable == "" {
				continue
			}
			// Asset names are ASCII. Reject ambiguous bindings on case-insensitive volumes.
			asset := strings.ToLower(layer.File)
			if previous, exists := variableAssets[asset]; exists && previous != layer.Data.Variable {
				return fmt.Errorf("dynamic JSON asset %q cannot bind to multiple variables", layer.File)
			}
			variableAssets[asset] = layer.Data.Variable
		}
	}
	var outputs []RTSPOutput
	var srtOutputs []SRTOutput
	var whipOutputs []WHIPOutput
	if c.LogLevel != "debug" && c.LogLevel != "info" && c.LogLevel != "warn" && c.LogLevel != "error" {
		return fmt.Errorf("log_level must be debug, info, warn, or error")
	}

	consumed, err := c.compositeInputs()
	if err != nil {
		return err
	}
	consumed, err = c.programInputs(consumed, filterSpecs)
	if err != nil {
		return err
	}
	sourceIDs := make(map[string]struct{}, len(c.Sources))
	identities := make(map[string]struct{})
	ptzEndpoints := make(map[string]bool)
	persistedPrograms := 0
	for _, source := range c.Sources {
		if !safeSIPToken.MatchString(source.ID) || source.ID == "." || source.ID == ".." {
			return fmt.Errorf("each source requires an id")
		}
		if _, exists := sourceIDs[source.ID]; exists {
			return fmt.Errorf("duplicate source id %q", source.ID)
		}
		sourceIDs[source.ID] = struct{}{}
		if source.VirtualSource != nil {
			if source.URL != "" || source.BackupURL != "" || source.RTSPListenIP != "" || source.ONVIF != (ONVIFConfig{}) || source.Composite != nil {
				return fmt.Errorf("source %q virtual_source cannot use url, backup_url, rtsp_listen_ip, ONVIF or composite", source.ID)
			}
			if err := source.VirtualSource.Validate(); err != nil {
				return fmt.Errorf("source %q: %w", source.ID, err)
			}
			if source.VirtualSource.PersistProgress {
				persistedPrograms++
				if persistedPrograms > MaxPersistedPrograms {
					return fmt.Errorf("virtual_source.persist_progress supports at most %d channels", MaxPersistedPrograms)
				}
			}
			if err := source.ValidateViewer(consumed[source.ID]); err != nil {
				return fmt.Errorf("source %q: %w", source.ID, err)
			}
		}
		var localIP net.IP
		if source.RTSPListenIP != "" {
			localIP = net.ParseIP(source.RTSPListenIP)
			if source.Composite != nil || localIP == nil || localIP.IsUnspecified() || localIP.IsMulticast() || localIP.Equal(net.IPv4bcast) {
				return fmt.Errorf("source %q rtsp_listen_ip requires a local unicast IP on an RTSP source", source.ID)
			}
		}
		for _, address := range []string{source.URL, source.BackupURL} {
			if address == "" && (source.URL != "" || source.Composite != nil || source.VirtualSource != nil) {
				continue
			}
			u, err := url.Parse(address)
			if err != nil || (u.Scheme != "rtsp" && u.Scheme != "rtsps") || u.Hostname() == "" || (u.Port() != "" && !validPort(u.Port())) {
				return fmt.Errorf("source %q requires a valid rtsp or rtsps URL", source.ID)
			}
			if peer := net.ParseIP(u.Hostname()); localIP != nil && peer != nil && (localIP.To4() == nil) != (peer.To4() == nil) {
				return fmt.Errorf("source %q rtsp_listen_ip must match the address family of the camera and backup", source.ID)
			}
		}
		if source.RTSPTransport != "" && source.RTSPTransport != "auto" && source.RTSPTransport != "tcp" && source.RTSPTransport != "udp" {
			return fmt.Errorf("source %q rtsp_transport must be auto, tcp, or udp", source.ID)
		}
		switch source.KeyframeRequest {
		case "", "off", "auto", "pli", "fir":
		default:
			return fmt.Errorf("source %q keyframe_request must be off, auto, pli, or fir", source.ID)
		}
		if source.Reconnect.MaxSecs > 3600 || source.Reconnect.MinDelay <= 0 || source.Reconnect.MaxDelay < source.Reconnect.MinDelay {
			return fmt.Errorf("source %q has invalid reconnect delays", source.ID)
		}
		if source.ReadTimeoutSecs < 0 || source.ReadTimeoutSecs > 3600 || source.IdleTimeoutSecs < 0 || source.IdleTimeoutSecs > 3600 {
			return fmt.Errorf("source %q read_timeout_seconds and idle_timeout_seconds must be 1-3600 or 0 for defaults", source.ID)
		}
		if source.PrimaryProbeSecs < 0 || (source.PrimaryProbeSecs > 0 && source.PrimaryProbeSecs < 5) || source.PrimaryProbeSecs > 3600 {
			return fmt.Errorf("source %q primary_probe_seconds must be 0 or 5-3600", source.ID)
		}
		if source.QueueSize < 0 || source.QueueSize > 1024 || source.QueueMaxKiB < 0 || source.QueueMaxKiB > 1<<20 || source.QueueMaxMS < 0 || source.QueueMaxMS > 60000 {
			return fmt.Errorf("source %q has invalid queue limits (queue_size 0-1024, queue_max_kib 0-1048576, queue_max_ms 0-60000)", source.ID)
		}
		if source.MaxSessions < 0 || source.MaxSessions > 65535 {
			return fmt.Errorf("source %q max_sessions must be 0-65535", source.ID)
		}
		if source.PSMuxRateKbps < 0 || source.PSMuxRateKbps > 1677721 {
			return fmt.Errorf("source %q ps_mux_rate_kbps must be 0-1677721", source.ID)
		}
		if err := validateONVIF(source.ID, source.ONVIF); err != nil {
			return err
		}
		if !source.Disabled && source.ONVIF.Endpoint != "" {
			endpoint := onvifEndpointKey(source.ONVIF.Endpoint)
			if web, exists := ptzEndpoints[endpoint]; exists && (web || source.ONVIF.WebControl) {
				return fmt.Errorf("source %q shares an ONVIF device endpoint with another source; configure Web PTZ on one direct source", source.ID)
			}
			ptzEndpoints[endpoint] = source.ONVIF.WebControl
		}
		if err := source.Recording.Validate(); err != nil {
			return fmt.Errorf("source %q recording: %w", source.ID, err)
		}
		if err := source.History.Validate(); err != nil {
			return fmt.Errorf("source %q history: %w", source.ID, err)
		}
		virtualIDs := make(map[string]string, len(source.VirtualChannels))
		for _, channel := range source.VirtualChannels {
			if !safeSIPToken.MatchString(channel.ID) || channel.ID == "." || channel.ID == ".." {
				return fmt.Errorf("source %q virtual channel requires a safe id", source.ID)
			}
			if _, exists := virtualIDs[channel.ID]; exists {
				return fmt.Errorf("source %q has duplicate virtual channel id %q", source.ID, channel.ID)
			}
			virtualIDs[channel.ID] = channel.ChannelID
			if channel.ChannelID != "" && !safeSIPToken.MatchString(channel.ChannelID) {
				return fmt.Errorf("source %q virtual channel %q has an unsafe channel_id", source.ID, channel.ID)
			}
			for name, dimension := range map[string]int{"x": channel.X, "y": channel.Y} {
				if dimension < 0 || dimension > 8192 || dimension%2 != 0 {
					return fmt.Errorf("source %q virtual channel %q %s must be an even value from 0 to 8192", source.ID, channel.ID, name)
				}
			}
			for name, dimension := range map[string]int{"width": channel.Width, "height": channel.Height} {
				if dimension < 16 || dimension > 8192 || dimension%2 != 0 {
					return fmt.Errorf("source %q virtual channel %q %s must be an even value from 16 to 8192", source.ID, channel.ID, name)
				}
			}
			for name, dimension := range map[string]int{"output_width": channel.OutputWidth, "output_height": channel.OutputHeight} {
				if dimension != 0 && (dimension < 16 || dimension > 8192 || dimension%2 != 0) {
					return fmt.Errorf("source %q virtual channel %q %s must be 0 or an even value from 16 to 8192", source.ID, channel.ID, name)
				}
			}
			if channel.Filter != "" && !filters[channel.Filter] {
				return fmt.Errorf("source %q virtual channel %q references an unknown filter %q", source.ID, channel.ID, channel.Filter)
			}
			if err := ValidateFilter(channel.FilterSpec(source.ID, filterSpecs[channel.Filter])); err != nil {
				return fmt.Errorf("source %q virtual channel %q filter: %w", source.ID, channel.ID, err)
			}
			if err := channel.Recording.Validate(); err != nil {
				return fmt.Errorf("source %q virtual channel %q recording: %w", source.ID, channel.ID, err)
			}
			if source.MaxSessions == 1 && channel.Recording.Enabled() {
				return fmt.Errorf("source %q virtual channel %q recording reserves one media session, max_sessions must be 0 or at least 2", source.ID, channel.ID)
			}
			for _, output := range channel.RTSPOutputs {
				if output.Filter != "" {
					return fmt.Errorf("source %q virtual channel %q RTSP output cannot select a second filter; bind the filter on the virtual channel", source.ID, channel.ID)
				}
			}
		}
		if source.Recording.Enabled() && source.MaxSessions == 1 {
			return fmt.Errorf("source %q recording reserves one media session, max_sessions must be 0 or at least 2", source.ID)
		}
		if err := source.validateLiveTargets(filterSpecs); err != nil {
			return err
		}
		if !source.hasOutput() && !consumed[source.ID] {
			return fmt.Errorf("source %q requires at least one GB28181, RTSP, SRT, WHIP, recording or composite output or a virtual program reference", source.ID)
		}
		for _, o := range source.RTSPOutputs {
			if !filters[o.Filter] {
				return fmt.Errorf("source %q references an unknown RTSP filter", source.ID)
			}
			outputs = append(outputs, o)
		}
		for _, channel := range source.VirtualChannels {
			outputs = append(outputs, channel.RTSPOutputs...)
		}
		for _, o := range source.SRTOutputs {
			if !filters[o.Filter] {
				return fmt.Errorf("source %q references an unknown SRT filter", source.ID)
			}
			srtOutputs = append(srtOutputs, o)
		}
		for _, o := range source.WHIPOutputs {
			if !filters[o.Filter] {
				return fmt.Errorf("source %q references an unknown WHIP filter", source.ID)
			}
			whipOutputs = append(whipOutputs, o)
		}
		for _, target := range source.Targets {
			if len(target.VirtualChannels) > 32 {
				return fmt.Errorf("source %q target %q supports at most 32 virtual channels", source.ID, target.ID)
			}
			if !filters[target.Filter] {
				return fmt.Errorf("source %q references an unknown GB filter", source.ID)
			}
			if target.Schedule != nil {
				if err := target.Schedule.Validate(); err != nil {
					return fmt.Errorf("source %q target %q schedule: %w", source.ID, target.ID, err)
				}
			}
			if !safeSIPToken.MatchString(target.ID) || !safeSIPToken.MatchString(target.ServerID) || !safeSIPToken.MatchString(target.Domain) || !safeSIPToken.MatchString(target.DeviceID) || !safeSIPToken.MatchString(target.ChannelID) || !safeSIPToken.MatchString(target.Username) || (target.RegistrationID != "" && !safeSIPToken.MatchString(target.RegistrationID)) {
				return fmt.Errorf("source %q target has an empty or unsafe SIP identifier", source.ID)
			}
			serverHost, port, err := net.SplitHostPort(target.Server)
			if err != nil || !validPort(port) || serverHost == "" || serverHost == "0.0.0.0" || serverHost == "::" || !validNetworkHost(serverHost) {
				return fmt.Errorf("source %q target %q server must be host:port with a valid UDP port", source.ID, target.ID)
			}
			for _, address := range target.MediaIPs {
				ip := net.ParseIP(address).To4()
				if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.Equal(net.IPv4bcast) {
					return fmt.Errorf("source %q target %q media_ips requires individual unicast IPv4 addresses", source.ID, target.ID)
				}
			}
			if target.Password == "" {
				return fmt.Errorf("source %q target %q password is empty (set it directly or via an environment variable)", source.ID, target.ID)
			}
			if target.StreamMode != "" && target.StreamMode != "auto" && target.StreamMode != "main" {
				return fmt.Errorf("source %q target %q stream_mode must be auto or main", source.ID, target.ID)
			}
			if target.RegisterExpires < 60 || target.RegisterExpires > 86400 || target.KeepaliveSeconds < 5 || target.KeepaliveSeconds > 3600 {
				return fmt.Errorf("source %q target %q has invalid registration/keepalive interval", source.ID, target.ID)
			}
			// All three names can identify an inbound request. They may coincide
			// within a target, but the registrar must route each to one target.
			serverHost = strings.ToLower(strings.TrimSuffix(serverHost, "."))
			if ip := net.ParseIP(serverHost); ip != nil {
				serverHost = ip.String()
			}
			portNumber, _ := strconv.Atoi(port)
			registrar := net.JoinHostPort(serverHost, strconv.Itoa(portNumber)) + "/"
			device, channel, registration := registrar+target.DeviceID, registrar+target.ChannelID, registrar+target.RegistrationUser()
			if _, exists := identities[device]; exists {
				return fmt.Errorf("duplicate device id for platform %q", target.Server)
			}
			if _, exists := identities[channel]; exists {
				return fmt.Errorf("duplicate channel id for platform %q", target.Server)
			}
			if _, exists := identities[registration]; exists {
				return fmt.Errorf("duplicate SIP registration identity for platform %q, set a unique registration_id", target.Server)
			}
			identities[device] = struct{}{}
			identities[channel] = struct{}{}
			identities[registration] = struct{}{}
			for _, id := range target.VirtualChannels {
				channelID := virtualIDs[id]
				if channelID == "" {
					return fmt.Errorf("source %q target %q requires a known virtual channel with channel_id", source.ID, target.ID)
				}
				key := registrar + channelID
				if _, exists := identities[key]; exists {
					return fmt.Errorf("duplicate virtual channel id for platform %q", target.Server)
				}
				identities[key] = struct{}{}
			}
		}
		for _, channel := range source.VirtualChannels {
			for _, target := range channel.Targets {
				if len(target.VirtualChannels) > 0 {
					return fmt.Errorf("source %q virtual channel %q target cannot advertise nested virtual channels", source.ID, channel.ID)
				}
				if target.Filter != "" {
					return fmt.Errorf("source %q virtual channel %q target %q cannot select a second filter", source.ID, channel.ID, target.ID)
				}
				if !filters[target.Filter] {
					return fmt.Errorf("source %q virtual channel %q references an unknown GB filter", source.ID, channel.ID)
				}
				if target.Schedule != nil {
					if err := target.Schedule.Validate(); err != nil {
						return fmt.Errorf("source %q virtual channel %q target %q schedule: %w", source.ID, channel.ID, target.ID, err)
					}
				}
				if !safeSIPToken.MatchString(target.ID) || !safeSIPToken.MatchString(target.ServerID) || !safeSIPToken.MatchString(target.Domain) || !safeSIPToken.MatchString(target.DeviceID) || !safeSIPToken.MatchString(target.ChannelID) || !safeSIPToken.MatchString(target.Username) || (target.RegistrationID != "" && !safeSIPToken.MatchString(target.RegistrationID)) {
					return fmt.Errorf("source %q virtual channel %q target has an empty or unsafe SIP identifier", source.ID, channel.ID)
				}
				serverHost, port, err := net.SplitHostPort(target.Server)
				if err != nil || !validPort(port) || serverHost == "" || serverHost == "0.0.0.0" || serverHost == "::" || !validNetworkHost(serverHost) {
					return fmt.Errorf("source %q virtual channel %q target %q server must be host:port with a valid UDP port", source.ID, channel.ID, target.ID)
				}
				for _, address := range target.MediaIPs {
					ip := net.ParseIP(address).To4()
					if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.Equal(net.IPv4bcast) {
						return fmt.Errorf("source %q virtual channel %q target %q media_ips requires individual unicast IPv4 addresses", source.ID, channel.ID, target.ID)
					}
				}
				if target.Password == "" {
					return fmt.Errorf("source %q virtual channel %q target %q password is empty (set it directly or via an environment variable)", source.ID, channel.ID, target.ID)
				}
				if target.StreamMode != "" && target.StreamMode != "auto" && target.StreamMode != "main" {
					return fmt.Errorf("source %q virtual channel %q target %q stream_mode must be auto or main", source.ID, channel.ID, target.ID)
				}
				if target.RegisterExpires < 60 || target.RegisterExpires > 86400 || target.KeepaliveSeconds < 5 || target.KeepaliveSeconds > 3600 {
					return fmt.Errorf("source %q virtual channel %q target %q has invalid registration/keepalive interval", source.ID, channel.ID, target.ID)
				}
				serverHost = strings.ToLower(strings.TrimSuffix(serverHost, "."))
				if ip := net.ParseIP(serverHost); ip != nil {
					serverHost = ip.String()
				}
				portNumber, _ := strconv.Atoi(port)
				registrar := net.JoinHostPort(serverHost, strconv.Itoa(portNumber)) + "/"
				device, channelKey, registration := registrar+target.DeviceID, registrar+target.ChannelID, registrar+target.RegistrationUser()
				if _, exists := identities[device]; exists {
					return fmt.Errorf("duplicate device id for platform %q", target.Server)
				}
				if _, exists := identities[channelKey]; exists {
					return fmt.Errorf("duplicate channel id for platform %q", target.Server)
				}
				if _, exists := identities[registration]; exists {
					return fmt.Errorf("duplicate SIP registration identity for platform %q, set a unique registration_id", target.Server)
				}
				identities[device], identities[channelKey], identities[registration] = struct{}{}, struct{}{}, struct{}{}
			}
		}
	}
	if err := c.validateDigitalCruises(filterSpecs); err != nil {
		return err
	}
	if err := validateDigitalPresets(c.DigitalPresets); err != nil {
		return err
	}
	if err := ValidateRTSP(c.RTSPListen, outputs); err != nil {
		return err
	}
	if err := ValidateSRT(srtOutputs); err != nil {
		return err
	}
	return ValidateWHIP(whipOutputs)
}

func validateONVIF(sourceID string, cfg ONVIFConfig) error {
	if cfg.Endpoint == "" {
		if cfg.WebControl {
			return fmt.Errorf("source %q ONVIF web_control requires an endpoint", sourceID)
		}
		if cfg.Username != "" || cfg.Password != "" || cfg.ProfileToken != "" {
			return fmt.Errorf("source %q has ONVIF credentials but no endpoint", sourceID)
		}
		return nil
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("source %q ONVIF endpoint must be an HTTP(S) URL without embedded credentials", sourceID)
	}
	if cfg.Username == "" || cfg.Password == "" {
		return fmt.Errorf("source %q ONVIF requires username and password when enabled", sourceID)
	}
	if cfg.WebControl && !ValidAccountID(sourceID) {
		return fmt.Errorf("source %q ONVIF web_control requires a source ID of at most 128 characters", sourceID)
	}
	if u.Port() != "" && !validPort(u.Port()) {
		return fmt.Errorf("source %q ONVIF endpoint has an invalid port", sourceID)
	}
	if u.Scheme == "http" && !safeSIPToken.MatchString(u.Hostname()) {
		return fmt.Errorf("source %q ONVIF over cleartext HTTP requires an IP address or simple host name", sourceID)
	}
	if cfg.RequestTimeoutSecs < 1 || cfg.RequestTimeoutSecs > 60 || cfg.WatchdogSecs < 1 || cfg.WatchdogSecs > 10 || cfg.SpeedScale <= 0 || cfg.SpeedScale > 1 || math.IsNaN(cfg.SpeedScale) || math.IsInf(cfg.SpeedScale, 0) {
		return fmt.Errorf("source %q has invalid ONVIF timeout, watchdog, or speed_scale", sourceID)
	}
	return nil
}

// Path, profile and account aliases within one ONVIF authority can address
// the same actuator. Use one controller for it when Web control is enabled.
func onvifEndpointKey(endpoint string) string {
	u, _ := url.Parse(endpoint) // validateONVIF has accepted this endpoint.
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	}
	port, _ := strconv.Atoi(u.Port())
	if port == 0 {
		port = 80
		if u.Scheme == "https" {
			port = 443
		}
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func validNetworkHost(host string) bool {
	return host == "" || host == "0.0.0.0" || host == "::" || net.ParseIP(host) != nil || safeSIPToken.MatchString(host)
}

func validPort(value string) bool {
	port, err := strconv.Atoi(value)
	return err == nil && port >= 1 && port <= 65535
}
