package cdp

import (
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// A Browser Use Cloud CDP URL carries its credential as ?token=; errors that quote the URL must not show it.

var tokenParam = regexp.MustCompile(`[?&]token=([^&#]+)`)

// tokenValues are base's ?token= values, a cloud browser's credential, raw and decoded,
// longest first; a base that does not parse gives every token=-like value.
func tokenValues(base string) []string {
	var raws, vals []string
	if u, err := url.Parse(base); err == nil {
		for _, kv := range strings.Split(u.RawQuery, "&") {
			k, v, _ := strings.Cut(kv, "=")
			if dk, err := url.QueryUnescape(k); err == nil && dk == "token" {
				raws = append(raws, v)
			}
		}
	} else {
		for _, m := range tokenParam.FindAllStringSubmatch(base, -1) {
			raws = append(raws, m[1])
		}
	}
	for _, v := range raws {
		vals = append(vals, v)
		if dec, err := url.QueryUnescape(v); err == nil && dec != v {
			vals = append(vals, dec)
		}
	}
	sort.Slice(vals, func(i, j int) bool { return len(vals[i]) > len(vals[j]) })
	return vals
}

// scrubbedError is an error whose text has its browser token hidden; errors.Is and As still see the original.
type scrubbedError struct {
	text string
	err  error
}

func (e scrubbedError) Error() string { return e.text }
func (e scrubbedError) Unwrap() error { return e.err }

// ScrubToken hides base's token values in err's text.
func ScrubToken(err error, base string) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	for _, t := range tokenValues(base) {
		if t != "" {
			text = strings.ReplaceAll(text, t, "[token]")
		}
	}
	if text == err.Error() {
		return err
	}
	return scrubbedError{text, err}
}
