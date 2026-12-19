package secrets

import (
	"net/url"
	"regexp"
	"strings"
)

var rtspURL = regexp.MustCompile(`(?i)rtsps?(?:://|%3a%2f%2f)[^\s"'<>]+`)

func RedactRTSPError(err error, rawURL string) string {
	if err == nil {
		return "unknown RTSP error"
	}
	message := err.Error()
	if rawURL != "" {
		message = strings.ReplaceAll(message, rawURL, "[redacted]")
		message = strings.ReplaceAll(message, url.QueryEscape(rawURL), "[redacted]")
		if parsed, parseErr := url.Parse(rawURL); parseErr == nil && parsed.User != nil {
			if password, ok := parsed.User.Password(); ok && password != "" {
				message = strings.ReplaceAll(message, password, "[redacted]")
			}
		}
	}
	return rtspURL.ReplaceAllString(message, "[redacted]")
}
