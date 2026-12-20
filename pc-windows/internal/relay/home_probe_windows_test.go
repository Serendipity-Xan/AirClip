package relay

import (
	"testing"

	"airclip/pc-windows/internal/protocol"
)

func TestDev21HomeExplicitPublicPresence(t *testing.T) {
	rows := make([]protocol.DeviceInfo, 4)
	markRosterPresence([]byte(`{"devices":[{"online":false},{"online":true},{},{"online":null}]}`), rows)
	for i, row := range rows {
		if row.PublicKnown != (i < 2) {
			t.Fatalf("row %d known=%t", i, row.PublicKnown)
		}
	}
}
