package model

import (
	"strings"
	"testing"
	"time"
)

func TestSanitizeLogMasksCredentials(t *testing.T) {
	// Assembled at run time so that secret scanners do not flag the fixtures.
	body := strings.Repeat("Ab3", 12)
	leaky := []string{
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
		"Authorization: ApiKey " + body,
		"Authorization: " + body + " " + body,
		`Authorization: Digest username="u", response="` + body + `"`,
		"Authorization: AWS4-HMAC-SHA256 Credential=x/y, Signature=" + body,
		"map[Accept:[*/*] Authorization:[Bearer " + body + "]]",
		`{"headers":{"Authorization":"ApiKey ` + body + `"}}`,
		"Cookie: a=1; session=" + body,
		"Set-Cookie: sid=" + body + "; Path=/",
		"X-Api-Key: " + body,
		`msg="{\"password\":\"` + body + `\"}"`,
		`msg="{\"password\":\"a b ` + body + `\"}"`,
		`{\\\"token\\\":\\\"` + body + `\\\"}`,
		`{"password":"a\"` + body + `"}`,
		`password='it\'s ` + body + `'`,
		"password=a,b;c&" + body,
		`{"Authorization":"Digest username=\"u\", response=\"` + body + `\""}`,
		`{\"Cookie\":\"a=\\\"x\\\"; session=` + body + `\"}`,
		"token: Bearer " + body,
		"token: ApiKey " + body,
		`msg="{\"password\":\"a\\\"` + body + `\"}"`,
		"password=[a]" + body,
		"api key: none, apikey=" + body,
		"DB_PASS=" + body,
		"pwd: " + body,
		"secret_key=" + body,
		"postgres://user:" + body + "@db:5432/x",
		"redis://:" + body + "@cache",
		"https://user:p@" + body + "@host/path",
		"https://user:p/" + body + "@host/path",
		"https://" + body + "@github.com/o/r.git",
		"secretKey=" + body,
		"password:\n  " + body,
		"password:\r\n" + body,
		"password: |\n  " + body,
		"token =\n\n" + body,
		"Bearer\n" + body,
		strings.Repeat("z", maxLogLine-20) + " 123456789:" + body,
		strings.Repeat("z", maxLogLine-20) + " x://user:" + body + "@host",
		"password:\n[" + body + "]",
		"[12.3]     password: |\n  a\n  " + body,
		"2026-11-29T10:00:00Z     tokens:\n- a\n- " + body,
		"    password: |\n[12.3]   a\n[12.4]   " + body,
		"tokens:\n- a\n- " + body,
		"password:\r\r\n" + body,
		"password:\t\v\n" + body,
		"password:" + strings.Repeat(" ", 2000) + "\n" + body,
		"bearer longtoken1 " + body,
		"basic basicbasic bearer " + body,
		"Nov 29 10:00:00 nas app[1]: password: |\nNov 29 10:00:00 nas app[1]:   a\nNov 29 10:00:00 nas app[1]:   " + body,
		"2026-11-29T10:00:00+01:00 nas app[1]: tokens:\n2026-11-29T10:00:00+01:00 nas app[1]: - a\n2026-11-29T10:00:00+01:00 nas app[1]: - " + body,
		"[  12.3] password: |\n[  12.4]   a\n[  12.5]   " + body,
		"web  | password: |\nweb  |   a\nweb  |   " + body,
		"Nov 29 10:00:00 nas app[1]: password:\nNov 29 10:00:00 nas app[1]:\nNov 29 10:00:00 nas app[1]: " + body,
		"password: |\n  first\n  " + body,
		"password: |2-\n  first\n\n  " + body,
		"password: > # note\n  a\n  " + body,
		"tokens:\n  - a\n  - " + body,
		"password:\n  a:\n    b\n  " + body,
		"-----BEGIN TEST KEY-----\nline\n" + body + "\n-----END TEST KEY-----",
		"private_key: |\n  -----BEGIN KEY-----\n  " + body + "\n  -----END KEY-----",
		`{"k":"-----BEGIN KEY-----\n` + body + `"}`,
		"-----BEGIN KEY-----\n" + body,
		"password:\ntoken:\n" + body,
		`{"accessKey":"` + body + `"}`,
		"privateKey: " + body,
		"authkey=" + body,
		"X-AuthKey: " + body,
		"https://host/path password=x@" + body,
		"postgres://u password=" + body + "@x",
		"bearer access_token: " + body,
		"basic password: " + body,
	}
	for _, line := range leaky {
		if got := SanitizeLog(line); strings.Contains(got, body) {
			t.Errorf("leaked: %q -> %q", line, got)
		}
	}
	// No rule may hide a secret from another one, whatever is next to it.
	for _, a := range leaky {
		for _, b := range leaky {
			if len(a)+len(b) > 1024 {
				continue // the long ones are about the cap, and slow in pairs
			}
			for _, sep := range []string{" ", "\n"} {
				if got := SanitizeLog(a + sep + b); strings.Contains(got, body) {
					t.Errorf("leaked: %q -> %q", a+sep+b, got)
				}
			}
		}
	}
	for _, line := range []string{"Nov 29 10:00:01 nas kernel: sda: 12:34:56 ok", "container plex healthy", "eth0: 00:11:22:33:44:55", "GET https://example.com/a?b=c 200", "authentication ok for user bob", "Nov 29 10:00:00 nas app[1]: ready\nNov 29 10:00:01 nas app[1]:   indented detail"} {
		if got := SanitizeLog(line); got != line {
			t.Errorf("altered %q -> %q", line, got)
		}
	}
}

// A log full of keys must not make the masking quadratic in practice.
func TestSanitizeLogIsFastOnLargeInput(t *testing.T) {
	start := time.Now()
	for _, unit := range []string{"token=a password: ", "x://", "bearer ", "a://b:c@d ", "-----BEGIN "} {
		SanitizeLog(strings.Repeat(unit, 4<<20/len(unit))) // one huge line
	}
	SanitizeLog(strings.Repeat("token:\n", 1<<16)) // many short ones
	if d := time.Since(start); d > 20*time.Second {
		t.Fatalf("took %v", d)
	}
	for _, head := range []string{"password:\n", "-----BEGIN KEY-----\n"} {
		if got := SanitizeLog(strings.Repeat("z", maxLogLine) + " " + head + "next-secret"); strings.Contains(got, "next-secret") {
			t.Errorf("value after a capped line leaked (%q)", head)
		}
	}
	if got := SanitizeLog(strings.Repeat("z", 4*maxLogLine)); len(got) > maxLogLine+len(redactedMark) {
		t.Errorf("line not capped: %d bytes", len(got))
	}
}

// FuzzSanitizeLog: a secret after a sensitive key never survives, whatever
// precedes it, and masking must not panic.
func FuzzSanitizeLog(f *testing.F) {
	f.Add("plain\n", "  ")
	f.Add("-----END X\n- password:\n", "\t")
	f.Add("Nov 29 10:00:00 nas a[1]: token:\n", "")
	f.Fuzz(func(t *testing.T, before, pad string) {
		secret := "Zq9Zq9Zq9Zq9Zq9Zq9"
		if strings.Contains(before+pad, "Zq9") {
			t.Skip()
		}
		pad = strings.Map(func(r rune) rune {
			if r == ' ' || r == '\t' {
				return r
			}
			return -1
		}, pad)
		for _, text := range []string{before + "password:" + pad + secret, before + "password:" + pad + "\n" + pad + secret} {
			if got := SanitizeLog(text); strings.Contains(got, secret) {
				t.Fatalf("leaked: %q -> %q", text, got)
			}
		}
	})
}
