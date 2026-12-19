package config

import "encoding/json"

// ParseSendNoticeSettings requires a complete desktop form. Unlike migration,
// a missing or null field must not silently re-enable a disabled event.
func ParseSendNoticeSettings(value string) (SendNoticePreferences, bool) {
	var v map[string]*bool
	if json.Unmarshal([]byte(value), &v) != nil || len(v) != 5 || v["enabled"] == nil || v["start"] == nil ||
		v["failure"] == nil || v["success"] == nil || v["sound"] == nil {
		return SendNoticePreferences{}, false
	}
	return SendNoticePreferences{
		Enabled: *v["enabled"], Start: *v["start"], Failure: *v["failure"], Success: *v["success"], Sound: *v["sound"],
	}, true
}
