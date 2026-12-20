package protocol

import "strings"

// ContainsPairingMaterial keeps pairing data out of persisted text previews and bodies.
func ContainsPairingMaterial(text, token string) bool {
	return (token != "" && strings.Contains(text, token)) || strings.Contains(strings.ToLower(text), "airclip://pair")
}
