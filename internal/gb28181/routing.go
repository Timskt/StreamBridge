package gb28181

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/emiago/sipgo/sip"

	"streambridge/internal/media"
)

func (t *targetState) registrationID() string {
	return t.cfg.RegistrationUser()
}

func (t *targetState) matchesUser(user string) bool {
	return t.matchesPrimary(user) || channelFanout(t.channels, user) != nil
}

func (t *targetState) matchesPrimary(user string) bool {
	return user != "" && (user == t.registrationID() || user == t.cfg.DeviceID || user == t.cfg.ChannelID)
}

func channelFanout(channels []Channel, id string) *media.Fanout {
	for _, channel := range channels {
		if channel.ID == id {
			return channel.Fanout
		}
	}
	return nil
}

func (t *targetState) explicitPrimary(user string) bool {
	return user != "" && user == t.cfg.ChannelID && user != t.registrationID() && user != t.cfg.DeviceID
}

func (t *targetState) requestChannel(req *sip.Request) (string, bool) {
	user, to := req.Recipient.User, sipToUser(req)
	virtualUser := channelFanout(t.channels, user) != nil
	virtualTo := channelFanout(t.channels, to) != nil
	if virtualUser && virtualTo && user != to || virtualUser && t.explicitPrimary(to) || virtualTo && t.explicitPrimary(user) {
		return "", false
	}
	if virtualTo {
		return to, true
	}
	if virtualUser {
		return user, true
	}
	return "", true
}

func (t *targetState) refreshServerIPs(ctx context.Context) error {
	if net.ParseIP(t.serverHost) != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", t.serverHost)
	if err != nil {
		return fmt.Errorf("resolve SIP registrar: %w", err)
	}
	t.addressMu.Lock()
	t.serverIPs = ips
	t.addressMu.Unlock()
	return nil
}

func (t *targetState) acceptsSource(remoteIP net.IP) bool {
	t.addressMu.RLock()
	defer t.addressMu.RUnlock()
	for _, ip := range t.serverIPs {
		if ip.Equal(remoteIP) {
			return true
		}
	}
	return false
}

// A platform may place its media receiver on a separate host. Those
// addresses must never grant permission to originate SIP requests.
func (t *targetState) acceptsMedia(ip net.IP) bool {
	if t.acceptsSource(ip) {
		return true
	}
	for _, address := range t.cfg.MediaIPs {
		if ip.Equal(net.ParseIP(address)) {
			return true
		}
	}
	return false
}

func (m *Manager) findTarget(req *sip.Request, deviceID string) *targetState {
	// Source() falls back to Via if the transport did not set a peer address.
	host, portText, err := net.SplitHostPort(req.MessageData.Source())
	if err != nil {
		return nil
	}
	ip := net.ParseIP(host)
	port, err := strconv.Atoi(portText)
	if ip == nil || err != nil {
		return nil
	}
	user := req.Recipient.User
	var to, from string
	if req.To() != nil {
		to = req.To().Address.User
	}
	if req.From() != nil {
		from = req.From().Address.User
	}
	if from == "" || (user == "" && to == "") {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var match, portMatch *targetState
	var matches, portMatches int
	for _, target := range m.targets {
		if !target.active.Load() || target.disabled.Load() {
			continue
		}
		if !target.acceptsSource(ip) || from != target.cfg.ServerID {
			continue
		}
		if (user != "" && !target.matchesUser(user)) || (to != "" && !target.matchesUser(to)) {
			continue
		}
		if deviceID != "" && deviceID != target.cfg.DeviceID && deviceID != target.cfg.ChannelID && channelFanout(target.channels, deviceID) == nil {
			continue
		}
		// Two registrars can share an IP and AOR. Use the full INVITE
		// transaction before falling back to the sender's current UDP port.
		// cancel rechecks under the registry lock when committing the reply.
		if req.Method == sip.CANCEL && len(m.targets) > 1 && !m.dialogs.matchesCancel(req, target) {
			continue
		}
		if req.Method == sip.ACK || req.Method == sip.BYE {
			id, err := requestID(req, target)
			channel, valid := target.requestChannel(req)
			// The registrar's Contact or device can address any dialog. An
			// explicit channel in either URI must identify that exact view.
			if target.explicitPrimary(user) || target.explicitPrimary(to) {
				channel = target.cfg.ChannelID
			}
			if err != nil || !valid || !m.dialogs.matchesChannel(id, channel) {
				continue
			}
		}
		matches++
		match = target
		if target.serverPort == port {
			portMatches++
			portMatch = target
		}
	}
	if matches == 1 {
		return match
	}
	if portMatches == 1 {
		return portMatch
	}
	return nil
}
