package callquality

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTranscriptionSlotsPreserveTerminalCapacity(t *testing.T) {
	for _, test := range []struct {
		name                         string
		cores, MHz, total, available int
		slots                        int
	}{
		{"small host", 4, 2400, 1900, 1300, 1},
		{"slow processor", 8, 1800, 16000, 15000, 1},
		{"two cores", 2, 3900, 16000, 15000, 1},
		{"four cores", 4, 2500, 16000, 15000, 2},
		{"memory limits scale", 8, 3300, 16000, 2400, 2},
		{"many cores", 16, 3300, 16000, 15000, maxTerminalTranscriptions},
		{"memory pressure", 8, 3300, 16000, 520, 0},
		{"metrics unavailable", 8, 0, 0, 0, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, test.slots, transcriptionSlots(test.cores, test.MHz, test.total, test.available))
		})
	}
}
