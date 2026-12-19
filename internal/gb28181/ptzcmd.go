package gb28181

import (
	"encoding/hex"
	"errors"
	"fmt"
)

var errUnsupportedPTZ = errors.New("PTZCmd contains unsupported control bits")

const (
	ptzPanRight = 0x01
	ptzPanLeft  = 0x02
	ptzTiltDown = 0x04
	ptzTiltUp   = 0x08
	ptzZoomIn   = 0x10
	ptzZoomOut  = 0x20
)

type PTZCommand struct {
	Pan  float64
	Tilt float64
	Zoom float64
	Stop bool
}

func DecodePTZCmd(value string) (PTZCommand, error) {
	var command PTZCommand
	if len(value) != 16 {
		return command, fmt.Errorf("PTZCmd must contain exactly 16 hexadecimal characters")
	}
	data, err := hex.DecodeString(value)
	if err != nil {
		return command, fmt.Errorf("PTZCmd is not valid hexadecimal")
	}
	if data[0] != 0xA5 || data[1] != 0x0F || data[2] != 0x01 {
		return command, fmt.Errorf("PTZCmd has an invalid header")
	}
	var checksum byte
	for _, value := range data[:7] {
		checksum += value
	}
	if checksum != data[7] {
		return command, fmt.Errorf("PTZCmd checksum is invalid")
	}
	actions := data[3]
	if actions & ^byte(0x3f) != 0 {
		return command, errUnsupportedPTZ
	}
	if actions&ptzPanRight != 0 && actions&ptzPanLeft != 0 {
		return command, fmt.Errorf("PTZCmd requests conflicting pan directions")
	}
	if actions&ptzTiltDown != 0 && actions&ptzTiltUp != 0 {
		return command, fmt.Errorf("PTZCmd requests conflicting tilt directions")
	}
	if actions&ptzZoomIn != 0 && actions&ptzZoomOut != 0 {
		return command, fmt.Errorf("PTZCmd requests conflicting zoom directions")
	}
	if data[6]&0x0f != 0 {
		return command, fmt.Errorf("PTZCmd contains unsupported zoom speed bits")
	}
	command.Pan = signedSpeed(actions, ptzPanRight, ptzPanLeft, data[4], 255)
	command.Tilt = signedSpeed(actions, ptzTiltUp, ptzTiltDown, data[5], 255)
	command.Zoom = signedSpeed(actions, ptzZoomIn, ptzZoomOut, data[6]>>4, 15)
	command.Stop = command.Pan == 0 && command.Tilt == 0 && command.Zoom == 0
	return command, nil
}

func signedSpeed(actions byte, positive, negative, speed, maximum byte) float64 {
	direction := 0.0
	if actions&positive != 0 {
		direction = 1
	} else if actions&negative != 0 {
		direction = -1
	}
	return direction * float64(speed) / float64(maximum)
}
