package config

import "testing"

func TestHistoryConfigValidation(t *testing.T) {
	if err := (HistoryConfig{}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (HistoryConfig{Seconds: 10}).Validate(); err == nil {
		t.Fatal("disabled history accepted limits")
	}
	if err := (HistoryConfig{Enabled: true, Seconds: 10, MaxMiB: 64, MaxFrames: 1000}).Validate(); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []HistoryConfig{
		{Enabled: true, Seconds: 0, MaxMiB: 64, MaxFrames: 1000},
		{Enabled: true, Seconds: 10, MaxMiB: 0, MaxFrames: 1000},
		{Enabled: true, Seconds: 10, MaxMiB: 64, MaxFrames: 0},
		{Enabled: true, Seconds: 3601, MaxMiB: 64, MaxFrames: 1000},
	} {
		if err := invalid.Validate(); err == nil {
			t.Errorf("accepted invalid history config: %+v", invalid)
		}
	}
}
