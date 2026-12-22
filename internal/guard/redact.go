package guard

import (
	"regexp"
	"sort"
)

// rule replaces every match of re with repl and counts it under kind.
type rule struct {
	kind string
	re   *regexp.Regexp
	repl string
}

// The order matters: the most specific shapes first, so a JWT is reported as
// a JWT and not as the value of a "token" key.
var rules = []rule{
	{"private_key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`), "[REDACTED:private_key]"},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]*`), "[REDACTED:jwt]"},
	{"url_credentials", regexp.MustCompile(`://[^/\s:@"]+:[^/\s@"]+@`), "://[REDACTED:credentials]@"},
	{"bearer", regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`), "$1 [REDACTED:token]"},
	{"api_key", regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{16,}|AKIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9]{20,}|xox[abprs]-[A-Za-z0-9-]{10,})\b`), "[REDACTED:api_key]"},
	// key=value and "key":"value" pairs whose key names a secret. "code" and
	// "otp" are here because the observed system logs one-time codes.
	{"secret_value", regexp.MustCompile(`(?i)(\b(?:[a-z0-9_-]*(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|credential)[a-z0-9_-]*|authorization|code|otp|pin)"?\s*[:=]\s*)"[^"]*"`), `$1"[REDACTED:secret]"`},
	{"secret_value", regexp.MustCompile(`(?i)(\b(?:[a-z0-9_-]*(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|credential)[a-z0-9_-]*|authorization|code|otp|pin)"?\s*[:=]\s*)('[^']*'|[^\s"',;}&\[]+)`), "$1[REDACTED:secret]"},
	{"email", regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`), "[REDACTED:email]"},
	{"phone", regexp.MustCompile(`\+[1-9](?:[ .-]?\(?\d\)?){7,14}\b|\b0[1-9](?:[ .-]?\d{2}){4}\b`), "[REDACTED:phone]"},
	{"hex_secret", regexp.MustCompile(`\b[0-9a-fA-F]{32,}\b`), "[REDACTED:hex]"},
}

// Redact masks secrets, tokens, e-mail addresses and phone numbers in s. It
// returns the masked text and how many matches of each kind were masked.
func Redact(s string) (string, map[string]int) {
	var counts map[string]int
	for _, r := range rules {
		n := len(r.re.FindAllStringIndex(s, -1))
		if n == 0 {
			continue
		}
		if counts == nil {
			counts = map[string]int{}
		}
		counts[r.kind] += n
		s = r.re.ReplaceAllString(s, r.repl)
	}
	return s, counts
}

// MergeCounts adds the counts of src into dst and returns dst.
func MergeCounts(dst, src map[string]int) map[string]int {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = map[string]int{}
	}
	for k, v := range src {
		dst[k] += v
	}
	return dst
}

// Kinds lists the kinds present in counts, sorted.
func Kinds(counts map[string]int) []string {
	kinds := make([]string, 0, len(counts))
	for k := range counts {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	return kinds
}
