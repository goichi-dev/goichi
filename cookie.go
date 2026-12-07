package goichi

import (
	"github.com/goichi-dev/goichi/core"
)

// SameSite values for Cookie.SameSite, re-exported from the core package.
const (
	SameSiteLax    = core.SameSiteLax
	SameSiteStrict = core.SameSiteStrict
	SameSiteNone   = core.SameSiteNone
)

// Cookie describes a cookie for Context.SetCookie; see core.Cookie.
type Cookie = core.Cookie
