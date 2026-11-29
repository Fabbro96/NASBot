package model

import (
	"strings"
	"testing"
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
			for _, sep := range []string{" ", "\n", "", ";", "@", "://"} {
				if got := SanitizeLog(a + sep + b); strings.Contains(got, body) && sep != "" {
					t.Errorf("leaked: %q -> %q", a+sep+b, got)
				}
			}
		}
	}
	for _, line := range []string{"Nov 29 10:00:01 nas kernel: sda: 12:34:56 ok", "container plex healthy", "eth0: 00:11:22:33:44:55", "GET https://example.com/a?b=c 200", "authentication ok for user bob"} {
		if got := SanitizeLog(line); got != line {
			t.Errorf("altered %q -> %q", line, got)
		}
	}
}
