package config

import (
	"encoding/json"
	"testing"
)

func TestDev18DropPositionConfig(t *testing.T) {
	for _, raw := range []string{
		`{"device_id":"fixture","device_name":"PC","token":"test"}`,
		`{"device_id":"fixture","device_name":"PC","token":"test","windows_drop_position":{"edge":"unknown","percent":44}}`,
		`{"device_id":"fixture","device_name":"PC","token":"test","windows_drop_position":{"edge":"left","percent":101}}`,
	} {
		cfg, _, err := unmarshalConfigWithDefaults([]byte(raw))
		if err != nil || cfg.DropPosition != (DropPosition{Edge: "top", Percent: 50}) {
			t.Fatal(raw, cfg.DropPosition, err)
		}
	}
	for _, percent := range []int{0, 50, 100} {
		want := DropPosition{Edge: "left", Percent: percent}
		cfg := Config{DeviceID: "fixture", DeviceName: "PC", Token: "test", DropPosition: want, Theme: "light", Accent: "teal"}
		data, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		got, _, err := unmarshalConfigWithDefaults(data)
		if err != nil || got.DropPosition != want || got.Theme != "light" || got.Accent != "teal" {
			t.Fatal(got.DropPosition, err)
		}
	}
}
