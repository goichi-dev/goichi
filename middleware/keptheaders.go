package middleware

import (
	"slices"
	"strings"

	"github.com/valyala/fasthttp"
)

var (
	// bodyHeaders say how a client has to read a body. An answer given again
	// without them is another answer: a download opens as a page of the site.
	bodyHeaders  = []string{"Content-Disposition", "Content-Security-Policy", "Content-Language", "Content-Encoding"}
	cacheHeaders = append([]string{"Location"}, bodyHeaders...)
)

func headerValues(h *fasthttp.ResponseHeader, names []string) []string {
	var values []string
	for i, name := range names {
		if v := h.Peek(name); len(v) > 0 {
			if values == nil {
				values = make([]string, len(names))
			}
			values[i] = string(v)
		}
	}
	return values
}

// keepHeaders returns the lines of the headers of names that changed since
// before was read, so those of the middleware in front are not kept.
func keepHeaders(h *fasthttp.ResponseHeader, names, before []string) string {
	var b strings.Builder
	for i, v := range headerValues(h, names) {
		if v == "" || before != nil && before[i] == v {
			continue
		}
		b.WriteString(names[i])
		b.WriteByte(':')
		b.WriteString(v)
		b.WriteByte('\n')
	}
	return b.String()
}

// putHeaders sets the headers kept, and nothing else a Store may hold.
func putHeaders(h *fasthttp.ResponseHeader, kept string) {
	for line := range strings.Lines(kept) {
		name, v, _ := strings.Cut(strings.TrimSuffix(line, "\n"), ":")
		if slices.Contains(cacheHeaders, name) && !strings.ContainsFunc(v, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) {
			h.Set(name, v)
		}
	}
}
