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

var (
	// secretKey is a sensitive key with its separator.
	secretKey = regexp.MustCompile(`(?i)` + secretKeyName + `s?\\*["']?[ \t]*[:=]`)
	// secretKeyAtEnd is a line whose value follows on the next lines: nothing, a
	// block scalar header or an opening bracket after the key, or a bare scheme.
	secretKeyAtEnd = regexp.MustCompile(`(?i)(?:` + secretKeyName + `s?\\*["']?[ \t]*[:=][ \t]*(?:[|>][0-9+-]*|[\[{("']|\\)?|\b(?:bearer|basic))[ \t]*(?:#.*)?$`)

	// secretValues are recognisable on their own. Group 1, when there is one, is
	// the context that stays readable.
	secretValues = []*regexp.Regexp{
		regexp.MustCompile(`(?i)(\b(?:bearer|basic)[ \t]+)[a-z0-9._~+/=-]{8,}.*`),
		regexp.MustCompile(`(?i)(/bot)\d+:[^/\s"]+`),
		regexp.MustCompile(`(?i)([?&](?:auth|token|api_key|apikey|password)=)[^&\s"]+`),
		regexp.MustCompile(`(?i)\b\d{6,12}:[a-z0-9_-]{30,}`),
		regexp.MustCompile(`(?i)\bAIza[a-z0-9_-]{30,}`),
		// scheme://user:password@host. Greedy: a password may contain "@" or "/".
		regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^\s/"'<>]*@`),
		regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^\s:/@"'<>]*:[^\s"'<>]*@`),
		regexp.MustCompile(`()-----BEGIN .*`),
	}
)

// logPrefix is what journald, syslog, dmesg and Docker Compose put before a line.
// Indentation only means something after it.
var logPrefix = regexp.MustCompile(`^(?:(?:[A-Z][a-z]{2} +\d{1,2} \d\d:\d\d:\d\d\S*|\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d\S*)(?: \S+ [^\s:\[]+(?:\[\d+\])?:)? ?|\[[^\]]*\] ?|[\w.-]+ +\| ?)`)

const (
	redactedMark = "[redacted]"
	// maxLogLine bounds the work on one line; the rest of it is dropped unseen.
	// The cut falls on a space, so a credential across it is dropped whole.
	maxLogLine = 16 << 10
)

// SanitizeLog masks credentials in log text that is about to leave the NAS. It
// must run on the whole text, before any truncation: a cut can drop the prefix
// that identifies the secret and leave the secret itself behind.
//
// It scans line by line, in time linear in the text. After a sensitive key
// everything up to the end of the line is masked, because finding where a value
// ends means agreeing with the quoting of whatever wrote the line. A value that
// starts on the next line is masked together with the lines indented under it,
// and a PEM block up to its end. The rules all look at the original line and the
// union of what they find is masked, so none can hide the context of another.
//
// It is best effort: a secret printed with nothing around it that says so cannot
// be told from ordinary text.
func SanitizeLog(text string) string {
	lines := strings.Split(text, "\n")
	inPEM := false
	pending := false // the next non-blank line is a value
	blockPrefixed := false
	blockIndent := -1 // lines indented deeper than this belong to a value

	for i, raw := range lines {
		line := strings.TrimRight(raw, " \t\r\v\f")
		if line == "" {
			continue
		}

		// Every line updates the whole state, however it ends up being masked.
		full := line
		cut := ""
		if len(line) > maxLogLine {
			cut = redactedMark
			line = line[:max(0, strings.LastIndexAny(line[:maxLogLine], " \t"))]
		}
		// The end of the line decides about the next one, so it is looked up in
		// the whole line.
		opensValue := secretKeyAtEnd.MatchString(full[max(0, len(full)-maxLogLine):])
		begin, end := strings.LastIndex(full, "-----BEGIN "), strings.LastIndex(full, "-----END ")
		wasPEM := inPEM
		inPEM = begin > end || (wasPEM && end < 0)

		prefix := logPrefix.FindString(line)
		body, prefixed := line[len(prefix):], prefix != ""
		if body == "" {
			// Only a prefix: no value yet, so a pending one stays pending. What
			// looks like a prefix may still be the value itself.
			pending = pending || opensValue
			if wasPEM || pending || blockIndent >= 0 {
				lines[i] = redactedMark
			} else {
				lines[i] = maskLine(line) + cut
			}
			continue
		}
		indent := len(body) - len(strings.TrimLeft(body, " \t"))
		// YAML allows the items of a list at the indentation of their key.
		item := body[indent:] == "-" || strings.HasPrefix(body[indent:], "- ")

		// Indentations behind a prefix and without one have nothing in common: then
		// anything indented at all counts as the value.
		limit := blockIndent
		if prefixed != blockPrefixed {
			limit = min(limit, 0)
		}
		inBlock := blockIndent >= 0 && (indent > limit || (indent == limit && item))
		whole := wasPEM || pending || inBlock
		if !whole {
			blockIndent = -1
		}
		pending = opensValue
		// Only a header opens a block, so a value line must not raise the bar. A
		// header of the other kind inside a block leaves nothing to compare with.
		if opensValue {
			switch {
			case blockIndent >= 0 && prefixed != blockPrefixed:
				blockIndent = 0
			case blockIndent < 0 || indent < blockIndent:
				blockIndent = indent
			}
			blockPrefixed = prefixed
		}

		if whole {
			lines[i] = redactedMark
			continue
		}
		lines[i] = maskLine(line) + cut
	}
	return strings.Join(lines, "\n")
}

// maskLine masks the credentials of a single line.
func maskLine(line string) string {
	var secrets [][2]int
	if m := secretKey.FindStringIndex(line); m != nil {
		// The first key is enough: everything after it goes.
		if strings.TrimSpace(line[m[1]:]) != "" {
			secrets = append(secrets, [2]int{m[1], len(line)})
		}
	}
	for _, rule := range secretValues {
		for _, m := range rule.FindAllStringSubmatchIndex(line, -1) {
			start := m[0]
			if len(m) > 2 && m[3] >= 0 {
				start = m[3]
			}
			secrets = append(secrets, [2]int{start, m[1]})
		}
	}
	if len(secrets) == 0 {
		return line
	}
	sort.Slice(secrets, func(i, j int) bool { return secrets[i][0] < secrets[j][0] })

	var b strings.Builder
	pos := 0
	for i := 0; i < len(secrets); {
		start, end := secrets[i][0], secrets[i][1]
		for i++; i < len(secrets) && secrets[i][0] <= end; i++ {
			end = max(end, secrets[i][1])
		}
		b.WriteString(line[pos:start])
		b.WriteString(redactedMark)
		pos = end
	}
	b.WriteString(line[pos:])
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
