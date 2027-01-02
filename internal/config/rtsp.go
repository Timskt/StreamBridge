package config

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

type RTSPOutput struct {
	ID         string `yaml:"id,omitempty" json:"id,omitempty"`
	Disabled   bool   `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	Path       string `yaml:"path,omitempty" json:"path"`
	Username   string `yaml:"username,omitempty" json:"username"`
	Password   string `yaml:"password,omitempty" json:"password"`
	PublishURL string `yaml:"publish_url,omitempty" json:"publish_url"`
	Filter     string `yaml:"filter,omitempty" json:"filter"`
}

// ValidateRTSP checks all sources together since they share a listener and
// must not compete to publish to the same remote stream.
func ValidateRTSP(listen string, outputs []RTSPOutput) error {
	if listen != "" {
		host, port, err := net.SplitHostPort(listen)
		if err != nil || !validNetworkHost(host) || !validPort(port) || strings.HasPrefix(port, "+") {
			return fmt.Errorf("RTSP listen address must be host:port with a valid TCP port")
		}
	}
	seen := make(map[string]bool, len(outputs))
	ids := make(map[string]bool)
	for i, output := range outputs {
		if output.ID != "" {
			if output.Path != "" || !ValidAppearanceToken(output.ID, 128) || ids[output.ID] {
				return fmt.Errorf("RTSP output %d requires a unique id for publishing only", i+1)
			}
			ids[output.ID] = true
		}
		if (output.Path == "") == (output.PublishURL == "") {
			return fmt.Errorf("RTSP output %d requires exactly one of path and publish_url", i+1)
		}
		if output.Filter != "" && !safeSIPToken.MatchString(output.Filter) {
			return fmt.Errorf("RTSP output %d has an invalid filter id", i+1)
		}
		if output.Path != "" || output.Username != "" || output.Password != "" {
			if !validRTSPCredentials(output.Username, output.Password) {
				return fmt.Errorf("RTSP output %d requires a valid username and password", i+1)
			}
		}
		var key string
		if output.Path != "" {
			if listen == "" {
				return fmt.Errorf("RTSP paths require a listen address")
			}
			path := strings.TrimPrefix(output.Path, "/")
			if !validRTSPPath(path) {
				return fmt.Errorf("RTSP output %d has an invalid path", i+1)
			}
			key = "/" + path
		} else {
			var err error
			key, err = publishDestination(output)
			if err != nil {
				return fmt.Errorf("RTSP output %d: %w", i+1, err)
			}
		}
		if seen[key] {
			return fmt.Errorf("RTSP output %d has a duplicate path or publish destination", i+1)
		}
		seen[key] = true
	}
	return nil
}

func validRTSPPath(path string) bool {
	for part := range strings.SplitSeq(path, "/") {
		if !safeSIPToken.MatchString(part) || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func validRTSPCredentials(user, password string) bool {
	return strings.TrimSpace(user) != "" && !strings.ContainsAny(user, "\r\n\x00:\"\\") &&
		strings.TrimSpace(password) != "" && !strings.ContainsAny(password, "\r\n\x00")
}

func publishDestination(output RTSPOutput) (string, error) {
	u, err := url.Parse(output.PublishURL)
	if err != nil || (u.Scheme != "rtsp" && u.Scheme != "rtsps") || u.Hostname() == "" ||
		!validNetworkHost(u.Hostname()) || strings.HasSuffix(u.Host, ":") || u.Fragment != "" ||
		(u.Port() != "" && !validPort(u.Port())) || strings.ContainsAny(u.Path, "\r\n\x00") {
		return "", fmt.Errorf("publish_url must be a valid RTSP or RTSPS URL")
	}
	if u.User != nil {
		password, _ := u.User.Password()
		if output.Username != "" || !validRTSPCredentials(u.User.Username(), password) {
			return "", fmt.Errorf("supply a username and password either in publish_url or in separate fields")
		}
		u.User = nil
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() || ip.IsMulticast() || ip.Equal(net.IPv4bcast) {
			return "", fmt.Errorf("publish_url requires a unicast destination")
		}
		host = ip.String()
	}
	port := 554
	if u.Scheme == "rtsps" {
		port = 322
	}
	if u.Port() != "" {
		port, _ = strconv.Atoi(u.Port())
	}
	u.Host = net.JoinHostPort(host, strconv.Itoa(port))
	return u.String(), nil
}
