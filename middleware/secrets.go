package middleware

import (
	"bytes"
	"encoding/json/jsontext"
	"io"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/goichi-dev/goichi/core"
)

const secretMask = "***"

// The names whose values a log never keeps, as plainName writes them: these, all
// that contain one of secretWords, and all that end in "token".
var (
	alwaysSecret = []string{
		"pwd", "passcode", "authorization", "cookie", "setcookie", "session", "sessionid", "jwt", "otp", "totp", "pin",
		"codeverifier", "clientassertion", "assertion", "signature", "sig", "cvv", "cvc", "cardnumber",
	}
	secretWords = []string{"password", "passwd", "passphrase", "secret", "apikey", "privatekey", "credential"}
)

type secretNames map[string]struct{}

type keptText struct {
	text string
	cut  bool
}

func newSecretNames(own []string) secretNames {
	s := make(secretNames, len(alwaysSecret)+len(own))
	for _, n := range alwaysSecret {
		s[n] = struct{}{}
	}
	for _, n := range own {
		if n = plainName(n); n != "" {
			s[n] = struct{}{}
		}
	}
	return s
}

func plainName(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || r == '-' || r == ' ' {
			return -1
		}
		return r
	}, strings.ToLower(name))
}

// has says whether name, or a part of a name such as user[password] or
// user.password, is secret.
func (s secretNames) has(name string) bool {
	if s.one(name) {
		return true
	}
	if !strings.ContainsAny(name, "[].") {
		return false
	}
	for part := range strings.FieldsFuncSeq(name, func(r rune) bool { return r == '[' || r == ']' || r == '.' }) {
		if s.one(part) {
			return true
		}
	}
	return false
}

func (s secretNames) one(name string) bool {
	name = plainName(name)
	if _, ok := s[name]; ok || strings.HasSuffix(name, "token") {
		return true
	}
	for _, w := range secretWords {
		if strings.Contains(name, w) {
			return true
		}
	}
	return false
}

// path masks the parameters of a route with a secret name, such as :token.
func (s secretNames) path(path string, params []core.Param) string {
	for _, p := range params {
		if p.Value != "" && s.one(p.Key) {
			path = strings.ReplaceAll(path, p.Value, secretMask)
		}
	}
	return path
}

// body returns what may be kept of a body: nothing for a type whose secrets
// cannot be told apart.
func (s secretNames) body(contentType, body []byte, limit int) keptText {
	if len(body) == 0 {
		return keptText{}
	}
	mime, _, _ := bytes.Cut(contentType, []byte(";"))
	mime = bytes.ToLower(bytes.TrimSpace(mime))
	switch {
	case bytes.Equal(mime, []byte("application/json")) || bytes.HasSuffix(mime, []byte("+json")):
		return s.json(body, limit)
	case bytes.Equal(mime, []byte("application/x-www-form-urlencoded")):
		return s.form(body, limit)
	}
	return keptText{}
}

// json masks before it cuts, and writes only what it has read as JSON, so that
// no secret is left where the text ends.
func (s secretNames) json(body []byte, limit int) keptText {
	out := make([]byte, 0, min(len(body), limit)+16)
	dec := jsontext.NewDecoder(bytes.NewBuffer(body), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	for len(out) <= limit {
		kind := dec.PeekKind()
		if kind == 0 {
			_, err := dec.ReadToken()
			return cutText(out, limit, err != io.EOF)
		}
		in, n := dec.StackIndex(dec.StackDepth())
		isName := in == '{' && n%2 == 0
		if kind != '}' && kind != ']' {
			switch {
			case in == '{' && !isName:
				out = append(out, ':')
			case n > 0 && in != 0:
				out = append(out, ',')
			case n > 0:
				out = append(out, '\n')
			}
		}
		switch kind {
		case '{', '}', '[', ']':
			if _, err := dec.ReadToken(); err != nil {
				return cutText(out, limit, true)
			}
			out = append(out, byte(kind))
			continue
		}
		v, err := dec.ReadValue()
		if err != nil {
			return cutText(out, limit, true)
		}
		out = append(out, v[:min(len(v), limit+1-len(out))]...)
		if !isName {
			continue
		}
		if name, err := jsontext.AppendUnquote(nil, v); err == nil && !s.has(string(name)) {
			continue
		}
		if dec.SkipValue() != nil {
			return cutText(out, limit, true)
		}
		out = append(out, `:"`+secretMask+`"`...)
	}
	return cutText(out, limit, true)
}

// form masks a query string or a URL-encoded form. There code is that of a login
// with OAuth; in JSON it mostly is the code of an error.
func (s secretNames) form(raw []byte, limit int) keptText {
	var out strings.Builder
	for pair := range bytes.SplitSeq(raw, []byte("&")) {
		if out.Len() > limit {
			break
		}
		if len(pair) == 0 {
			continue
		}
		if out.Len() > 0 {
			out.WriteByte('&')
		}
		name, value, has := bytes.Cut(pair, []byte("="))
		out.Write(name)
		if !has {
			continue
		}
		out.WriteByte('=')
		plain, err := url.QueryUnescape(string(name))
		if err != nil || plain == "code" || s.has(plain) {
			out.WriteString(secretMask)
			continue
		}
		out.Write(value)
	}
	return cutText([]byte(out.String()), limit, false)
}

func cutText(b []byte, limit int, cut bool) keptText {
	if len(b) > limit {
		b, cut = b[:limit], true
		for range utf8.UTFMax - 1 {
			if r, size := utf8.DecodeLastRune(b); r != utf8.RuneError || size != 1 {
				break
			}
			b = b[:len(b)-1]
		}
	}
	return keptText{text: strings.ToValidUTF8(string(bytes.TrimRight(b, "\n")), "\uFFFD"), cut: cut}
}
