package gb28181

import (
	"strings"
	"testing"

	"streambridge/internal/config"
)

func TestMANSCDPDeclaredGBEncoding(t *testing.T) {
	for _, encoding := range []string{"GB2312", "gbk", "GB18030"} {
		prefix := `<?xml version="1.0" encoding="` + encoding + `"?>`
		body := []byte(prefix + "<Control><CmdType>DeviceControl</CmdType><SN>1</SN><DeviceID>channel</DeviceID><PTZCmd>A50F0100000000B5</PTZCmd></Control>")
		if cmd, err := parseCommand(body); err != nil || cmd.DeviceID != "channel" {
			t.Fatalf("read %s command: %v", encoding, err)
		}
		if cmd, err := parseDeviceControl(body); err != nil || cmd.PTZCmd != "A50F0100000000B5" {
			t.Fatalf("read %s control: %v", encoding, err)
		}
		mixed := []byte(prefix + "<Query><CmdType>Catalog</CmdType><SN>1</SN><DeviceID>通道</DeviceID></Query>")
		if _, err := parseCommand(mixed); err == nil {
			t.Fatal("accepted a non-ASCII body with an incompatible declaration")
		}
	}
}

func TestCatalogEscapesValues(t *testing.T) {
	target := config.Platform{DeviceID: "device", ChannelID: "channel", Name: "A & B"}
	body := string(catalogXML(target, "1", true))
	if !strings.Contains(body, "A &amp; B") {
		t.Fatalf("catalog did not escape XML: %s", body)
	}
	if strings.Contains(body, "A & B") {
		t.Fatal("catalog contains unescaped ampersand")
	}
	if !strings.Contains(body, "<PTZType>1</PTZType>") {
		t.Fatal("ONVIF-enabled channel should advertise PTZ")
	}
	if withoutPTZ := string(catalogXML(target, "1", false)); !strings.Contains(withoutPTZ, "<PTZType>0</PTZType>") {
		t.Fatal("channel without ONVIF should not advertise PTZ")
	}
}
