package config

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

// GroupGeneration is process-local. Bind the local preference to the durable
// group epoch and the exact incarnation of the selected peer across restarts.
func (c Config) pullBinding(id string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q/%q/%d/%q/%d", c.DeviceID, c.Token, c.ReceiptEpoch, id, c.WindowsPeerVersion(id)))))
}

func (c *Config) SetPullSource(id, fingerprint string) {
	c.DefaultPullID, c.PullBinding, c.PullFingerprint = "", "", ""
	if !validRoutePeer(c.DeviceID, id) || c.Hidden(id) || c.WindowsRemoved(id) {
		return
	}
	if pin := c.Routes[id].Fingerprint; pin != "" {
		if fingerprint != "" && !strings.EqualFold(pin, fingerprint) {
			return
		}
		fingerprint = pin
	}
	c.DefaultPullID, c.PullBinding, c.PullFingerprint = id, c.pullBinding(id), fingerprint
}

func (c *Config) validatePullSource() {
	id := c.DefaultPullID
	if id == "" || c.PullBinding != c.pullBinding(id) {
		c.SetPullSource("", "")
		return
	}
	c.SetPullSource(id, c.PullFingerprint)
}
