package middleware

import (
	"bytes"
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
	secretWords = [][]byte{
		[]byte("password"), []byte("passwd"), []byte("passphrase"), []byte("secret"), []byte("apikey"),
		[]byte("privatekey"), []byte("credential"),
	}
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
func (s secretNames) has(name []byte) bool {
	if s.one(name) {
		return true
	}
	if !bytes.ContainsAny(name, "[].") {
		return false
	}
	for part := range bytes.FieldsFuncSeq(name, func(r rune) bool { return r == '[' || r == ']' || r == '.' }) {
		if s.one(part) {
			return true
		}
	}
	return false
}

func (s secretNames) one(name []byte) bool {
	var buf [64]byte
	plain := buf[:0]
	for _, b := range name {
		if b >= utf8.RuneSelf || len(plain) == len(buf) {
			return s.plain([]byte(plainName(string(name))))
		}
		switch {
		case b == '_' || b == '-' || b == ' ':
			continue
		case 'A' <= b && b <= 'Z':
			b += 'a' - 'A'
		}
		plain = append(plain, b)
	}
	return s.plain(plain)
}

// plain is one for a name as plainName writes it.
func (s secretNames) plain(name []byte) bool {
	if _, ok := s[string(name)]; ok || bytes.HasSuffix(name, []byte("token")) {
		return true
	}
	for _, w := range secretWords {
		if bytes.Contains(name, w) {
			return true
		}
	}
	return false
}

// path masks the parameters of a route with a secret name, such as :token.
func (s secretNames) path(path string, params []core.Param) string {
	for _, p := range params {
		if p.Value != "" && s.one([]byte(p.Key)) {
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
	mime = bytes.TrimSpace(mime)
	if string(mime) == "application/json" {
		return s.json(body, limit)
	}
	mime = bytes.ToLower(mime)
	switch {
	case bytes.Equal(mime, []byte("application/json")) || bytes.HasSuffix(mime, []byte("+json")):
		return s.json(body, limit)
	case bytes.Equal(mime, []byte("application/x-www-form-urlencoded")):
		return s.form(body, limit)
	}
	return keptText{}
}

// form masks a query string or a URL-encoded form. There code is that of a login
// with OAuth; in JSON it mostly is the code of an error.
func (s secretNames) form(raw []byte, limit int) keptText {
	var buf [256]byte
	out := buf[:0]
	for pair := range bytes.SplitSeq(raw, []byte("&")) {
		if len(out) > limit {
			break
		}
		if len(pair) == 0 {
			continue
		}
		if len(out) > 0 {
			out = append(out, '&')
		}
		name, value, has := bytes.Cut(pair, []byte("="))
		out = append(out, name...)
		if !has {
			continue
		}
		out = append(out, '=')
		if s.formName(name) {
			out = append(out, secretMask...)
			continue
		}
		out = append(out, value...)
	}
	return cutText(out, limit, false)
}

// formName says whether the value of a name in a form is masked, as it is when
// the name cannot be read.
func (s secretNames) formName(name []byte) bool {
	if bytes.ContainsAny(name, "%+") {
		plain, err := url.QueryUnescape(string(name))
		if err != nil {
			return true
		}
		name = []byte(plain)
	}
	return string(name) == "code" || s.has(name)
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
