package model

import (
	"regexp"
	"sort"
	"strings"
)

// secretInText matches credentials that ride along inside transport errors.
//
// tgbotapi builds every request URL as "<endpoint>/bot<TOKEN>/<method>", and the
// *url.Error that http.Client returns embeds that URL verbatim: Error() is
// "Post \"https://api.telegram.org/bot123456:AAF.../getMe\": dial tcp ...". So
// every logged Telegram error carries the bot token, and because logging goes to
// stdout as well the token also lands in the systemd journal.
var secretInText = regexp.MustCompile(`(?i)(/bot\d+:[^/\s"]+)|([?&](?:auth|token|api_key|apikey|password)=)[^&\s"]+`)

// SanitizeSecrets masks the credentials embedded in an error or a text.
//
// It lives in pkg/model rather than in internal/app because internal/app imports
// pkg/commands: a sanitizer only internal/app could reach would force
// pkg/commands to carry a second copy of the pattern, and a pattern that drifts
// between two copies silently re-opens the leak in whichever copy was not
// updated. pkg/model is the lowest package both already import.
func SanitizeSecrets(text string) string {
	if text == "" {
		return text
	}
	return secretInText.ReplaceAllStringFunc(text, func(match string) string {
		switch {
		case len(match) > 0 && match[0] == '/':
			return "/bot<token>:redacted"
		case len(match) > 0 && (match[0] == '?' || match[0] == '&'):
			return match[:strings.IndexByte(match, '=')+1] + "redacted"
		default:
			return "redacted"
		}
	})
}

// secretKeyName matches the names that announce a credential.
const secretKeyName = `(?:authorization|cookie|pass(?:word|wd|phrase|code)?|pwd|secret|token|credentials?|[_-]key|(?:api|access|private|secret|auth|account|master|encryption|signing)[_ -]?key|x-[a-z0-9-]*key)`

// secretLogRules find credentials in log text. Group 1, when there is one, is
// the context that stays readable; the rest of the match is the secret.
//
// After a sensitive key everything up to the end of the line is a secret.
// Finding where the value ends means agreeing with the quoting and escaping of
// whatever wrote the line, and every disagreement is a leak; the rest of that
// line is a cheap price, the text is only a diagnostic aid.
var secretLogRules = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(` + secretKeyName + `\\*["']?[ \t]*[:=][ \t]*)[^\n]+`),
	// The same with the value on the next line. Separate rules: in a single one
	// an empty value would consume the key of the following line.
	regexp.MustCompile(`(?i)(` + secretKeyName + `\\*["']?[ \t]*[:=][ \t]*(?:[|>][+-]?)?[ \t\r]*\n\s*)[^\n]+`),
	regexp.MustCompile(`(?i)(\b(?:bearer|basic)[ \t\r]*\n\s*)[a-z0-9._~+/=-]{8,}`),
	regexp.MustCompile(`(?i)(\b(?:bearer|basic)[ \t]+)[a-z0-9._~+/=-]{8,}`),
	regexp.MustCompile(`(?i)(/bot)\d+:[^/\s"]+`),
	regexp.MustCompile(`(?i)([?&](?:auth|token|api_key|apikey|password)=)[^&\s"]+`),
	regexp.MustCompile(`(?i)\b\d{6,12}:[a-z0-9_-]{30,}`),
	regexp.MustCompile(`(?i)\bAIza[a-z0-9_-]{30,}`),
	// scheme://user:password@host. Greedy: a password may contain "@" or "/".
	regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^\s/"'<>]*@`),
	regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^\s:/@"'<>]*:[^\s"'<>]*@`),
}

// SanitizeLog masks credentials in log text that is about to leave the NAS. It
// must run on the whole text, before any truncation: a cut can drop the prefix
// that identifies the secret and leave the secret itself behind.
//
// Every rule looks at the original text and the union of what they found is
// masked, so no rule can consume the context another one needs.
//
// It is best effort: a secret printed with nothing around it that says so cannot
// be told from ordinary text.
func SanitizeLog(text string) string {
	var secrets [][2]int
	for _, rule := range secretLogRules {
		for off := 0; off < len(text); {
			m := rule.FindStringSubmatchIndex(text[off:])
			if m == nil {
				break
			}
			start, end := off+m[0], off+m[1]
			next := end
			if len(m) > 2 && m[3] > m[0] {
				// Resume right after the context, not after the secret: what
				// looks like a value may be the key of the next one.
				start = off + m[3]
				next = start
			}
			secrets = append(secrets, [2]int{start, end})
			off = next
		}
	}
	if len(secrets) == 0 {
		return text
	}
	sort.Slice(secrets, func(i, j int) bool { return secrets[i][0] < secrets[j][0] })

	var b strings.Builder
	pos := 0
	for i := 0; i < len(secrets); {
		start, end := secrets[i][0], secrets[i][1]
		for i++; i < len(secrets) && secrets[i][0] <= end; i++ {
			end = max(end, secrets[i][1])
		}
		b.WriteString(text[pos:start])
		b.WriteString("[redacted]")
		pos = end
	}
	b.WriteString(text[pos:])
	return b.String()
}

// SanitizeErr returns err with any credential masked, keeping the original in
// the chain so errors.Is/errors.As keep working.
func SanitizeErr(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	masked := SanitizeSecrets(text)
	if masked == text {
		return err
	}
	return sanitizedError{msg: masked, err: err}
}

// sanitizedError is an error whose message is scrubbed but whose cause is kept.
type sanitizedError struct {
	msg string
	err error
}

func (e sanitizedError) Error() string { return e.msg }
func (e sanitizedError) Unwrap() error { return e.err }
