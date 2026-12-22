//go:build ignore

// Used only by TELEMETRY_TEST_GO=1 to exercise StreamBridge's actual reader.
package main

import (
	"os"

	"streambridge/internal/config"
	"streambridge/internal/overlaydata"
)

func main() {
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		panic(err)
	}
	object, err := overlaydata.Parse(data)
	if err != nil {
		panic(err)
	}
	selector := &config.OverlayData{Field: "sensor.t", Prefix: "温度 ", Suffix: " ℃", Max: new(31.0)}
	if object.Text(selector) != os.Args[2] {
		panic("unexpected overlay text")
	}
}
