package pluginui

import (
	"bufio"
	"strings"
	"testing"
)

func TestPluginInstallReadsConfirmationKeys(t *testing.T) {
	for input, want := range map[string]Answer{
		"y": Accept, "Y": Accept, "\x1b[A": Cancel,
		"\x1by": Cancel, "\r": Cancel, "\x03": Cancel,
		"": Cancel,
	} {
		got, err := ReadInstallAnswer(bufio.NewReader(strings.NewReader(input)), true)
		if err != nil || got != want {
			t.Fatalf("input %q: got %v err %v want %v", input, got, err, want)
		}
	}
}
