package gb28181

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"

	"streambridge/internal/control"
)

type deviceControlRequest struct {
	CmdType  string `xml:"CmdType"`
	SN       string `xml:"SN"`
	DeviceID string `xml:"DeviceID"`
	PTZCmd   string `xml:"PTZCmd"`
	Info     struct {
		ControlPriority string            `xml:"ControlPriority"`
		Unknown         []controlXMLField `xml:",any"`
	} `xml:"Info"`
	Unknown   []controlXMLField `xml:",any"`
	XMLName   xml.Name
	Namespace string `xml:"xmlns,attr"`
}

type controlXMLField struct {
	XMLName xml.Name
	Value   string `xml:",chardata"`
}

func parseDeviceControl(body []byte) (deviceControlRequest, error) {
	var request deviceControlRequest
	if err := decodeMANSCDP(body, &request); err != nil {
		return deviceControlRequest{}, fmt.Errorf("invalid DeviceControl XML")
	}
	if request.XMLName.Local != "Control" || request.XMLName.Space != "" || request.Namespace != "" {
		return deviceControlRequest{}, fmt.Errorf("invalid DeviceControl root element or namespace")
	}
	if request.CmdType != "DeviceControl" || strings.TrimSpace(request.SN) == "" || strings.TrimSpace(request.DeviceID) == "" {
		return deviceControlRequest{}, fmt.Errorf("DeviceControl is missing CmdType, SN, or DeviceID")
	}
	return request, nil
}

func (r deviceControlRequest) unsupportedAction() bool {
	return len(r.Unknown) > 0 || len(r.Info.Unknown) > 0
}

func (m *Manager) handleDeviceControl(ctx context.Context, target *targetState, controller control.PTZ, request deviceControlRequest, channels ...Channel) {
	result := "OK"
	info := ""
	if request.DeviceID != target.cfg.DeviceID && request.DeviceID != target.cfg.ChannelID && channelFanout(channels, request.DeviceID) == nil {
		result = "ERROR"
		info = "DEVICE_NOT_FOUND"
	} else if request.unsupportedAction() || strings.TrimSpace(request.PTZCmd) == "" {
		result = "ERROR"
		info = "UNSUPPORTED_CONTROL"
	} else {
		decoded, err := DecodePTZCmd(request.PTZCmd)
		if errors.Is(err, errUnsupportedPTZ) {
			result = "ERROR"
			info = "UNSUPPORTED_CONTROL"
		} else if err != nil {
			result = "ERROR"
			info = "INVALID_PTZ_CMD"
		} else {
			if controller == nil {
				result = "ERROR"
				info = "PTZ_NOT_CONFIGURED"
			} else if err := controller.Execute(ctx, control.PTZMotion{Pan: decoded.Pan, Tilt: decoded.Tilt, Zoom: decoded.Zoom, Stop: decoded.Stop}); err != nil {
				result = "ERROR"
				info = "CAMERA_CONTROL_FAILED"
				if ctx.Err() == nil {
					m.log("ONVIF PTZ command failed", "source", target.sourceID, "target", target.cfg.ID, "error", err)
				}
			}
		}
	}
	if err := m.sendMessage(ctx, target, deviceControlResponseXML(request, result, info)); err != nil && ctx.Err() == nil {
		m.log("send DeviceControl response failed", "target", target.cfg.ID, "error", err)
	}
}

func deviceControlResponseXML(request deviceControlRequest, result, info string) []byte {
	response := struct {
		XMLName  xml.Name `xml:"Response"`
		CmdType  string   `xml:"CmdType"`
		SN       string   `xml:"SN"`
		DeviceID string   `xml:"DeviceID"`
		Result   string   `xml:"Result"`
		Info     string   `xml:"Info,omitempty"`
	}{
		CmdType: "DeviceControl", SN: request.SN, DeviceID: request.DeviceID, Result: result, Info: info,
	}
	data, _ := xml.Marshal(response)
	return append([]byte(xml.Header), data...)
}
