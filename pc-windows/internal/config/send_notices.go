package config

import (
	"encoding/json"
	"runtime"
)

// SendNoticePreferences controls outgoing notifications only. Disabling the
// master switch must not clear the user's event or sound choices.
type SendNoticePreferences struct {
	Enabled bool `json:"enabled"`
	Start   bool `json:"start"`
	Failure bool `json:"failure"`
	Success bool `json:"success"`
	Sound   bool `json:"sound"`
}

func defaultSendNotices() SendNoticePreferences {
	return SendNoticePreferences{Enabled: true, Failure: true, Success: true, Sound: true}
}

// Preserve explicit false, including an all-off profile, in partial configs.
func (p *SendNoticePreferences) UnmarshalJSON(data []byte) error {
	type fields SendNoticePreferences
	v := fields(defaultSendNotices())
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*p = SendNoticePreferences(v)
	return nil
}

func (c Config) SendNotices() SendNoticePreferences {
	if c.WindowsSendNotices == nil {
		return defaultSendNotices()
	}
	return *c.WindowsSendNotices
}

func (c *Config) SetSendNotices(p SendNoticePreferences) {
	c.WindowsSendNotices = &p
}

func (c *Config) normalizeSendNotices() {
	if runtime.GOOS == "windows" && c.WindowsSendNotices == nil {
		c.SetSendNotices(defaultSendNotices())
	}
}
