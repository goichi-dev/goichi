package core

import (
	"bytes"
	"fmt"
	"strings"
	"time"

	"github.com/valyala/fasthttp"
)

var (
	schemeHTTPS        = []byte("https")
	headerForwardProto = []byte("X-Forwarded-Proto")
)

const (
	hostPrefix    = "__Host-"
	securePrefix  = "__Secure-"
	maxCookieSize = 4096

	// SameSite values for Cookie.SameSite.
	SameSiteLax    = "Lax"
	SameSiteStrict = "Strict"
	SameSiteNone   = "None"
)

// Cookie describes a cookie for Context.SetCookie. The zero value of each
// field is the safe choice: the cookie is HttpOnly, SameSite=Lax, valid for
// the whole site (Path "/"), and Secure whenever the request arrived over
// HTTPS.
type Cookie struct {
	Name  string
	Value string
	// Path defaults to "/".
	Path   string
	Domain string
	// MaxAge is the lifetime in seconds. Zero leaves it unset, making a session
	// cookie unless Expires is set; a negative value deletes the cookie.
	MaxAge  int
	Expires time.Time
	// SameSite is SameSiteLax (the default), SameSiteStrict or SameSiteNone.
	// SameSiteNone always marks the cookie Secure, as browsers require.
	SameSite string
	// ScriptReadable lets the page's JavaScript read the cookie. By default it
	// is HttpOnly, which keeps it out of reach of an injected script.
	ScriptReadable bool
	// Secure sends the cookie only over HTTPS. It is set automatically when the
	// request arrived over HTTPS, and for names starting with __Secure- or
	// __Host-, which browsers keep only when Secure; set it to require HTTPS on
	// any request.
	Secure bool
	// Partitioned keeps a cross-site cookie separate per top-level site (CHIPS).
	// It requires Secure, which it sets.
	Partitioned bool
}

// IsHTTPS reports whether the request reached the client side over HTTPS: on a
// TLS connection, or through a proxy that terminated TLS and set
// X-Forwarded-Proto: https.
//
// The header is sent by the client unless a proxy in front of the app replaces
// it, so a client can claim HTTPS over plain HTTP. goichi uses IsHTTPS to add
// protection (Secure cookies, Strict-Transport-Security), which a false claim
// cannot weaken, and in middleware.HTTPSRedirect, which a false claim gets past.
// Do not use it to allow anything, such as accepting a
// login only over HTTPS, unless every request reaches the app through a proxy
// that sets X-Forwarded-Proto itself.
func IsHTTPS(ctx *fasthttp.RequestCtx) bool {
	if ctx.IsTLS() {
		return true
	}
	v := ctx.Request.Header.PeekCanonical(headerForwardProto)
	if i := bytes.IndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	return bytes.EqualFold(bytes.TrimSpace(v), schemeHTTPS)
}

// IsHTTPS reports whether the request arrived over HTTPS; see the package
// function IsHTTPS.
func (c *Context) IsHTTPS() bool {
	return IsHTTPS(c.RequestCtx)
}

// Cookie returns the value of the request cookie name, or the empty string.
func (c *Context) Cookie(name string) string {
	return string(c.RequestCtx.Request.Header.Cookie(name))
}

// SetCookie adds a Set-Cookie header to the response. It returns an error, and
// sets nothing, when the name is not a valid cookie name, when the value holds
// a character a cookie value cannot carry (such as a space, a quote, a comma,
// a semicolon or a backslash: encode such values first), when Path or Domain
// holds a control character or a semicolon, or when SameSite is not one of the
// SameSite constants. Path is percent-decoded before it is sent, so a control
// character encoded in it ("%00") is refused too. A response carries one
// cookie per name: setting a name again replaces the earlier one.
func (c *Context) SetCookie(ck Cookie) error {
	if err := checkCookie(ck); err != nil {
		return err
	}
	fc := fasthttp.AcquireCookie()
	defer fasthttp.ReleaseCookie(fc)

	fc.SetKey(ck.Name)
	fc.SetValue(ck.Value)
	if ck.Path == "" {
		fc.SetPath("/")
	} else {
		fc.SetPath(ck.Path)
		if p := string(fc.Path()); hasControl(p) || strings.Contains(p, ";") {
			return fmt.Errorf("goichi: path of cookie %q has an invalid character once decoded", ck.Name)
		}
	}
	if ck.Domain != "" {
		fc.SetDomain(ck.Domain)
	}
	switch {
	case ck.MaxAge < 0:
		fc.SetValue("")
		fc.SetExpire(fasthttp.CookieExpireDelete)
	case ck.MaxAge > 0:
		fc.SetMaxAge(ck.MaxAge)
	}
	if ck.MaxAge >= 0 && !ck.Expires.IsZero() {
		fc.SetExpire(ck.Expires)
	}
	fc.SetHTTPOnly(!ck.ScriptReadable)

	secure := ck.Secure || ck.Partitioned || ck.SameSite == SameSiteNone ||
		strings.HasPrefix(ck.Name, hostPrefix) || strings.HasPrefix(ck.Name, securePrefix) || c.IsHTTPS()
	fc.SetSecure(secure)
	switch ck.SameSite {
	case "", SameSiteLax:
		fc.SetSameSite(fasthttp.CookieSameSiteLaxMode)
	case SameSiteStrict:
		fc.SetSameSite(fasthttp.CookieSameSiteStrictMode)
	case SameSiteNone:
		fc.SetSameSite(fasthttp.CookieSameSiteNoneMode)
	}
	fc.SetPartitioned(ck.Partitioned)

	c.RequestCtx.Response.Header.SetCookie(fc)
	return nil
}

// ClearCookie tells the client to delete the named cookies, which must have
// been set with Path "/" and no Domain. Delete a cookie set with another Path or
// Domain with SetCookie, giving the same Path and Domain and a negative MaxAge.
func (c *Context) ClearCookie(names ...string) {
	for _, name := range names {
		_ = c.SetCookie(Cookie{Name: name, MaxAge: -1})
	}
}

func checkCookie(ck Cookie) error {
	if ck.Name == "" {
		return fmt.Errorf("goichi: cookie name is empty")
	}
	for i := 0; i < len(ck.Name); i++ {
		if !isTokenChar(ck.Name[i]) {
			return fmt.Errorf("goichi: cookie name %q has an invalid character", ck.Name)
		}
	}
	if len(ck.Name)+len(ck.Value) > maxCookieSize {
		return fmt.Errorf("goichi: cookie %q is larger than the %d bytes browsers keep", ck.Name, maxCookieSize)
	}
	if strings.HasPrefix(ck.Name, hostPrefix) && (ck.Domain != "" || ck.Path != "" && ck.Path != "/") {
		return fmt.Errorf("goichi: cookie %q has the __Host- prefix, which requires Path \"/\" and no Domain", ck.Name)
	}
	for i := 0; i < len(ck.Value); i++ {
		if !isCookieValueChar(ck.Value[i]) {
			return fmt.Errorf("goichi: value of cookie %q has a character a cookie cannot carry; encode it first", ck.Name)
		}
	}
	for _, attr := range [...]string{ck.Path, ck.Domain} {
		for i := 0; i < len(attr); i++ {
			if b := attr[i]; b < 0x20 || b == 0x7f || b == ';' {
				return fmt.Errorf("goichi: path or domain of cookie %q has an invalid character", ck.Name)
			}
		}
	}
	switch ck.SameSite {
	case "", SameSiteLax, SameSiteStrict, SameSiteNone:
	default:
		return fmt.Errorf("goichi: cookie %q has unknown SameSite %q", ck.Name, ck.SameSite)
	}
	return nil
}

// isTokenChar reports whether b may appear in an RFC 7230 token, the syntax of
// a cookie name.
func isTokenChar(b byte) bool {
	if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' {
		return true
	}
	switch b {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}

// isCookieValueChar reports whether b is an RFC 6265 cookie-octet.
func isCookieValueChar(b byte) bool {
	return b == 0x21 || b >= 0x23 && b <= 0x2b || b >= 0x2d && b <= 0x3a ||
		b >= 0x3c && b <= 0x5b || b >= 0x5d && b <= 0x7e
}
