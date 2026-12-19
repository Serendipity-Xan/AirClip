package tray

import (
	"testing"
	"time"
)

func TestDev18OfflineNoticePlacement(t *testing.T) {
	if offlineLifetime != 2*time.Second {
		t.Fatal("wrong lifetime")
	}
	for _, work := range []rect{{0, 0, 1920, 1040}, {-1920, 48, 0, 1080}, {40, -1040, 1366, 0}, {0, 0, 320, 170}} {
		for _, dpi := range []int32{96, 120, 144, 192} {
			b := offlineBox(work, dpi)
			if b.Left < work.Left || b.Top < work.Top || work.Right-b.Right != scale(12, dpi) || work.Bottom-b.Bottom != scale(12, dpi) || b.Bottom <= b.Top || b.Right <= b.Left {
				t.Fatal(work, dpi, b)
			}
		}
	}
}
