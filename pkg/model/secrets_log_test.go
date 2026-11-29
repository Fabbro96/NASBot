package model

import (
	"strings"
	"testing"
)

func TestSanitizeLogMasksCredentials(t *testing.T) {
	// Assembled at run time so that secret scanners do not flag the fixtures.
	body := strings.Repeat("Ab3", 12)
	for _, line := range []string{
		"GET /bot123456789:" + body + "/getMe",
		"token seen 123456789:" + body + " here",
		"Authorization: Bearer " + body,
		"Authorization: Basic " + body,
		`"authorization": "` + body + `"`,
		"sent bearer " + body,
		"password=" + body,
		"DB_PASSWORD: " + body,
		`{"api_key": "` + body + ` with spaces"}`,
		"key AIza" + body,
	} {
		if got := SanitizeLog(line); strings.Contains(got, body) {
			t.Errorf("leaked: %q -> %q", line, got)
		}
	}
	for _, line := range []string{"Nov 29 10:00:01 nas kernel: sda: 12:34:56 ok", "container plex healthy", "eth0: 00:11:22:33:44:55"} {
		if got := SanitizeLog(line); got != line {
			t.Errorf("altered %q -> %q", line, got)
		}
	}
}
