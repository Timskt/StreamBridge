package gb28181

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestParseDeviceControlAcceptsPTZAndPriority(t *testing.T) {
	body := []byte("<Control><CmdType>DeviceControl</CmdType><SN>1</SN><DeviceID>channel</DeviceID><PTZCmd>A50F0100000000B5</PTZCmd><Info><ControlPriority>5</ControlPriority></Info></Control>")
	request, err := parseDeviceControl(body)
	if err != nil {
		t.Fatal(err)
	}
	if request.unsupportedAction() || request.SN != "1" || request.DeviceID != "channel" {
		t.Fatalf("unexpected parsed control: %+v", request)
	}
}

func TestParseDeviceControlMarksOtherActionsUnsupported(t *testing.T) {
	body := []byte("<Control><CmdType>DeviceControl</CmdType><SN>2</SN><DeviceID>channel</DeviceID><PTZCmd>A50F0100000000B5</PTZCmd><PresetCmd><PresetIndex>1</PresetIndex></PresetCmd></Control>")
	request, err := parseDeviceControl(body)
	if err != nil {
		t.Fatal(err)
	}
	if !request.unsupportedAction() {
		t.Fatal("non-PTZ DeviceControl action must not be passed through")
	}
}

func TestDeviceControlResponseEscapesFields(t *testing.T) {
	request := deviceControlRequest{SN: "1&2", DeviceID: "camera<1>"}
	response := deviceControlResponseXML(request, "ERROR", "UNSUPPORTED_CONTROL")
	var decoded struct {
		CmdType  string `xml:"CmdType"`
		SN       string `xml:"SN"`
		DeviceID string `xml:"DeviceID"`
		Result   string `xml:"Result"`
		Info     string `xml:"Info"`
	}
	if err := xml.Unmarshal(response, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.CmdType != "DeviceControl" || decoded.SN != request.SN || decoded.DeviceID != request.DeviceID || decoded.Result != "ERROR" {
		t.Fatalf("unexpected XML response: %+v", decoded)
	}
	if !strings.Contains(string(response), "&amp;") || !strings.Contains(string(response), "&lt;") {
		t.Fatalf("response text was not escaped: %s", response)
	}
}

func TestParseDeviceControlRejectsNestedPresetCommand(t *testing.T) {
	body := []byte("<Control><CmdType>DeviceControl</CmdType><SN>2</SN><DeviceID>channel</DeviceID><PTZCmd>A50F0100000000B5</PTZCmd><Info><PresetCmd><PresetIndex>1</PresetIndex></PresetCmd></Info></Control>")
	request, err := parseDeviceControl(body)
	if err != nil {
		t.Fatal(err)
	}
	if !request.unsupportedAction() {
		t.Fatal("nested non-PTZ action must be explicitly unsupported")
	}
}
