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
	SN, DeviceID, PTZCmd string
	otherAction          bool
}

type controlXMLField struct {
	value   string
	present bool
}

// encoding/xml normally keeps the last value for a repeated scalar and
// ignores child elements inside its text. Both are ambiguous for motion.
func (f *controlXMLField) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	if f.present || start.Name.Space != "" {
		return fmt.Errorf("duplicate or namespaced DeviceControl field")
	}
	var scalar struct {
		Text  string    `xml:",chardata"`
		Child *struct{} `xml:",any"`
	}
	if err := d.DecodeElement(&scalar, &start); err != nil {
		return err
	}
	if scalar.Child != nil {
		return fmt.Errorf("nested DeviceControl field")
	}
	f.value, f.present = scalar.Text, true
	return nil
}

type controlXMLInfo struct {
	ControlPriority controlXMLField
	Unknown         *struct{} `xml:",any"`
	present         bool
}

func (i *controlXMLInfo) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	if i.present || start.Name.Space != "" {
		return fmt.Errorf("duplicate or namespaced DeviceControl Info")
	}
	type fields controlXMLInfo
	if err := d.DecodeElement((*fields)(i), &start); err != nil {
		return err
	}
	i.present = true
	return nil
}

func parseDeviceControl(body []byte) (deviceControlRequest, error) {
	var wire struct {
		XMLName                       xml.Name `xml:"Control"`
		Namespace                     string   `xml:"xmlns,attr"`
		CmdType, SN, DeviceID, PTZCmd controlXMLField
		Info                          controlXMLInfo
		Unknown                       *struct{} `xml:",any"`
	}
	if err := decodeMANSCDP(body, &wire); err != nil {
		return deviceControlRequest{}, fmt.Errorf("invalid DeviceControl XML")
	}
	if wire.XMLName.Space != "" || wire.Namespace != "" {
		return deviceControlRequest{}, fmt.Errorf("invalid DeviceControl root element or namespace")
	}
	if wire.CmdType.value != "DeviceControl" || strings.TrimSpace(wire.SN.value) == "" || strings.TrimSpace(wire.DeviceID.value) == "" {
		return deviceControlRequest{}, fmt.Errorf("DeviceControl is missing CmdType, SN, or DeviceID")
	}
	return deviceControlRequest{
		SN: wire.SN.value, DeviceID: wire.DeviceID.value, PTZCmd: wire.PTZCmd.value,
		otherAction: wire.Unknown != nil || wire.Info.Unknown != nil,
	}, nil
}

func (r deviceControlRequest) unsupportedAction() bool {
	return r.otherAction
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
