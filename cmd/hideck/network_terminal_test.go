package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseTerminalSIMDevices(t *testing.T) {
	ids, err := parseTerminalSIMDevices("")
	require.NoError(t, err)
	require.Empty(t, ids)
	ids, err = parseTerminalSIMDevices(" modem-1, modem-2,modem-1 ")
	require.NoError(t, err)
	require.Equal(t, []string{"modem-1", "modem-2"}, ids)
	for _, value := range []string{"modem-1,", "modem/1", "..", "modem\x001", strings.Repeat("a", 201)} {
		_, err = parseTerminalSIMDevices(value)
		require.Error(t, err)
	}
}
