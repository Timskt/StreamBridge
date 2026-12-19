package gb28181

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

type Offer struct {
	RemoteIP    string
	RemotePort  int
	PayloadType uint8
	SSRC        uint32
	SSRCText    string
	StreamMode  string
	TCP         bool
}

func ParseOffer(body []byte, fallbackIP string) (Offer, error) {
	var offer Offer
	sessionIP := fallbackIP
	mediaIP := ""
	inVideo := false
	var offered [128]bool
	var mapped [128]bool
	var mediaSection bool
	var setup, connection string
	ssrcSet := false
	for _, raw := range strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "m=") {
			mediaSection = true
			inVideo = strings.HasPrefix(line, "m=video ")
		}
		switch {
		case strings.HasPrefix(line, "c=IN IP4 "):
			ip := strings.TrimSpace(strings.TrimPrefix(line, "c=IN IP4 "))
			if inVideo {
				mediaIP = ip
			} else if !mediaSection {
				sessionIP = ip
			}
		case strings.HasPrefix(line, "m=video "):
			fields := strings.Fields(line)
			if len(fields) < 4 || offer.RemotePort != 0 {
				return Offer{}, fmt.Errorf("expected one video media line")
			}
			switch fields[2] {
			case "RTP/AVP":
			case "TCP/RTP/AVP":
				offer.TCP = true
			default:
				return Offer{}, fmt.Errorf("unsupported RTP transport")
			}
			port, err := strconv.Atoi(fields[1])
			if err != nil || port < 1 || port > 65535 {
				return Offer{}, fmt.Errorf("invalid remote RTP port")
			}
			offer.RemotePort = port
			for _, value := range fields[3:] {
				if pt, parseErr := strconv.Atoi(value); parseErr == nil && pt > 95 && pt <= 127 {
					offered[pt] = true
				}
			}
		case strings.HasPrefix(line, "a=setup:") && (inVideo || !mediaSection):
			setup = strings.TrimSpace(strings.TrimPrefix(line, "a=setup:"))
		case strings.HasPrefix(line, "a=connection:") && (inVideo || !mediaSection):
			connection = strings.TrimSpace(strings.TrimPrefix(line, "a=connection:"))
		case strings.HasPrefix(line, "a=rtpmap:") && inVideo:
			fields := strings.Fields(strings.TrimPrefix(line, "a=rtpmap:"))
			if len(fields) == 2 {
				pt, parseErr := strconv.Atoi(fields[0])
				if parseErr == nil && pt >= 96 && pt <= 127 && offered[pt] {
					if mapped[pt] {
						return Offer{}, fmt.Errorf("duplicate video payload mapping")
					}
					mapped[pt] = true
					if strings.EqualFold(fields[1], "PS/90000") {
						offer.PayloadType = uint8(pt)
					}
				}
			}
		case line == "a=recvonly" || line == "a=sendrecv":
			if inVideo || !mediaSection {
				offer.StreamMode = "recvonly"
			}
		case line == "a=sendonly":
			if inVideo || !mediaSection {
				offer.StreamMode = "sendonly"
			}
		case line == "a=inactive":
			if inVideo || !mediaSection {
				offer.StreamMode = "inactive"
			}
		case strings.HasPrefix(line, "y="):
			value := strings.TrimSpace(strings.TrimPrefix(line, "y="))
			parsed, err := strconv.ParseUint(value, 10, 32)
			if err != nil || parsed == 0 {
				return Offer{}, fmt.Errorf("invalid GB28181 SSRC")
			}
			offer.SSRC = uint32(parsed)
			offer.SSRCText = value
			ssrcSet = true
		}
	}
	if mediaIP != "" {
		sessionIP = mediaIP
	}
	remoteIP := net.ParseIP(sessionIP)
	if remoteIP == nil || remoteIP.To4() == nil || remoteIP.IsUnspecified() || remoteIP.IsMulticast() || remoteIP.Equal(net.IPv4bcast) {
		return Offer{}, fmt.Errorf("invalid remote SDP address")
	}
	if offer.RemotePort == 0 {
		return Offer{}, fmt.Errorf("SDP has no video RTP port")
	}
	if offer.TCP && ((setup != "passive" && setup != "actpass") || (connection != "" && connection != "new")) {
		return Offer{}, fmt.Errorf("TCP media requires a new connection to a passive receiver")
	}
	// GB platforms sometimes omit rtpmap for the conventional PS PT 96.
	if offer.PayloadType == 0 && offered[96] && !mapped[96] {
		offer.PayloadType = 96
	}
	if offer.PayloadType == 0 {
		return Offer{}, fmt.Errorf("SDP has no dynamic PS/90000 video payload type")
	}
	if offer.StreamMode != "" && offer.StreamMode != "recvonly" {
		return Offer{}, fmt.Errorf("unsupported SDP video direction %s", offer.StreamMode)
	}
	if !ssrcSet {
		offer.SSRC = uint32(time.Now().UnixNano())
		if offer.SSRC == 0 {
			offer.SSRC = 1
		}
		offer.SSRCText = fmt.Sprintf("%010d", offer.SSRC)
	}
	offer.RemoteIP = sessionIP
	return offer, nil
}

func BuildAnswer(deviceID, advertisedIP string, localPort int, ssrc string, payloadType uint8, _ string) []byte {
	return Offer{SSRCText: ssrc, PayloadType: payloadType}.answer(deviceID, advertisedIP, localPort)
}

func (offer Offer) answer(deviceID, advertisedIP string, localPort int) []byte {
	ssrc, payloadType := offer.SSRCText, offer.PayloadType
	transport, attributes := "RTP/AVP", ""
	if offer.TCP {
		// RFC 4145 section 4.1. The active endpoint has no listening socket.
		localPort = 9
		transport = "TCP/RTP/AVP"
		attributes = "a=setup:active\r\na=connection:new\r\n"
	}
	if ssrc == "" {
		ssrc = "0000000001"
	}
	if payloadType > 127 {
		payloadType = 96
	}
	now := time.Now().Unix()
	return []byte(fmt.Sprintf("v=0\r\n"+
		"o=%s %d %d IN IP4 %s\r\n"+
		"s=Play\r\n"+
		"c=IN IP4 %s\r\n"+
		"t=0 0\r\n"+
		"m=video %d %s %d\r\n"+
		"a=sendonly\r\n%s"+
		"a=rtpmap:%d PS/90000\r\n"+
		"y=%s\r\n", deviceID, now, now, advertisedIP, advertisedIP, localPort, transport, payloadType, attributes, payloadType, ssrc))
}
