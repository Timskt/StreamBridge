package gb28181

import (
	"fmt"
	"testing"
)

func makePTZCmd(actions, pan, tilt, zoom byte) string {
	data := []byte{0xA5, 0x0F, 0x01, actions, pan, tilt, zoom, 0}
	for _, value := range data[:7] {
		data[7] += value
	}
	return fmt.Sprintf("%X", data)
}

func TestDecodePTZCmdPanTiltZoom(t *testing.T) {
	command, err := DecodePTZCmd(makePTZCmd(ptzPanRight|ptzTiltUp|ptzZoomIn, 255, 128, 0xF0))
	if err != nil {
		t.Fatal(err)
	}
	if command.Pan != 1 || command.Tilt <= 0.5 || command.Zoom != 1 || command.Stop {
		t.Fatalf("unexpected PTZ command: %+v", command)
	}
}

func TestDecodePTZCmdStop(t *testing.T) {
	command, err := DecodePTZCmd(makePTZCmd(0, 0, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if !command.Stop {
		t.Fatalf("expected stop command: %+v", command)
	}
}

func TestDecodePTZCmdRejectsMalformedCommands(t *testing.T) {
	tests := map[string]string{
		"bad length":            "A50F01",
		"bad header":            "000F0101000000B5",
		"conflicting pan":       makePTZCmd(ptzPanRight|ptzPanLeft, 1, 0, 0),
		"unsupported zoom bits": makePTZCmd(ptzZoomIn, 0, 0, 0xF1),
		"unsupported action":    makePTZCmd(0x40, 0, 0, 0),
	}
	badChecksum := makePTZCmd(ptzPanRight, 1, 0, 0)
	badChecksum = badChecksum[:14] + "00"
	tests["bad checksum"] = badChecksum
	for name, value := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodePTZCmd(value); err == nil {
				t.Fatal("expected malformed command to be rejected")
			}
		})
	}
}
