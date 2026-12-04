package books

import (
	"encoding/json"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
)

// The release checks are ported from the runbook's jq, which runs Oniguruma regexes with
// lookaheads and Unicode \s, \d and \b. regexp2 has the same semantics, so the patterns are
// carried over verbatim instead of being rewritten for RE2.

func rx(pattern string) *regexp2.Regexp {
	re := regexp2.MustCompile(pattern, regexp2.None)
	re.MatchTimeout = 250 * time.Millisecond
	return re
}

func test(re *regexp2.Regexp, s string) bool {
	ok, err := re.MatchString(s)
	return err == nil && ok
}

func gsub(re *regexp2.Regexp, s, repl string) string {
	out, err := re.Replace(s, repl, -1, -1)
	if err != nil {
		return s
	}
	return out
}

// scan returns the first capture group of every match, like jq's scan with one group.
func scan(re *regexp2.Regexp, s string) []string {
	var out []string
	m, err := re.FindStringMatch(s)
	for err == nil && m != nil {
		out = append(out, m.GroupByNumber(1).String())
		m, err = re.FindNextMatch(m)
	}
	return out
}

// asciiDowncase lowers only A-Z, as jq's ascii_downcase does.
func asciiDowncase(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

func truthy(v any) bool { return v != nil && v != false }

// orElse is jq's `a // b`.
func orElse(a, b any) any {
	if truthy(a) {
		return a
	}
	return b
}

func field(v any, path ...string) any {
	for _, k := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func num(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

// tostring is jq's tostring: strings pass through, everything else is its JSON text.
func tostring(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if n, ok := num(v); ok {
		return formatNumber(n)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func formatNumber(n float64) string {
	if n == math.Trunc(n) && math.Abs(n) < 1e17 {
		return strconv.FormatInt(int64(n), 10)
	}
	return strconv.FormatFloat(n, 'g', -1, 64)
}

// tonumber is jq's `tonumber?`: numbers pass through, numeric strings are parsed.
func tonumber(v any) (float64, bool) {
	if n, ok := num(v); ok {
		return n, true
	}
	if s, ok := v.(string); ok {
		f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		return f, err == nil
	}
	return 0, false
}

func jqEqual(a, b any) bool {
	if x, ok := num(a); ok {
		y, ok := num(b)
		return ok && x == y
	}
	return reflect.DeepEqual(a, b)
}

func inlist(x string, l []string) bool {
	for _, y := range l {
		if x == y {
			return true
		}
	}
	return false
}

func allin(xs, l []string) bool {
	for _, x := range xs {
		if !inlist(x, l) {
			return false
		}
	}
	return true
}

// tsv is jq's @tsv for one row.
func tsv(fields ...any) string {
	esc := strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`)
	out := make([]string, len(fields))
	for i, f := range fields {
		switch v := f.(type) {
		case nil:
			out[i] = ""
		case string:
			out[i] = esc.Replace(v)
		case bool:
			out[i] = strconv.FormatBool(v)
		default:
			out[i] = esc.Replace(tostring(v))
		}
	}
	return strings.Join(out, "\t")
}
