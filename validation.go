package goichi

import (
	"errors"
	"fmt"
	"reflect"

	"github.com/goichi-dev/goichi/internal/netutil"
)

// ValidateConfig checks the application configuration for required fields
// and potential misconfigurations (fail-fast).
func (a *App) ValidateConfig() error {
	var errs []error

	if a.Config.Server.AppName == "" {
		errs = append(errs, errors.New("appName is required"))
	}

	if err := a.checkAuth(); err != nil {
		errs = append(errs, err)
	}

	if err := netutil.CheckTLS(a.Config.Server.TLSCertFile, a.Config.Server.TLSKeyFile); err != nil {
		errs = append(errs, err)
	}

	if c := a.Config.Server.TLSConfig; c != nil {
		if a.Config.Server.TLSCertFile != "" || a.Config.Server.TLSKeyFile != "" {
			errs = append(errs, errors.New("TLSConfig is set together with TLSCertFile or TLSKeyFile: set one of them"))
		}
		if len(c.Certificates) == 0 && c.GetCertificate == nil && c.GetConfigForClient == nil {
			errs = append(errs, errors.New("TLSConfig has no certificate: set Certificates, GetCertificate or GetConfigForClient"))
		}
	}

	if a.Config.Server.Multiprocess {
		if a.Config.Server.NumChildren < 0 {
			errs = append(errs, errors.New("numChildren cannot be negative"))
		}
	}

	if a.Config.Docs.Enable && a.Config.Docs.Path != "" && a.Config.Docs.Path[0] != '/' {
		errs = append(errs, errors.New("docs path must start with '/'"))
	}

	if a.Config.Server.EnablePortMultiplexing {
		if len(a.GetProtocols().GetAll()) == 0 {
			errs = append(errs, errors.New("at least one protocol must be registered when port multiplexing is enabled"))
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("configuration validation failed: %v", errs)
	}
	return nil
}

// checkAuth refuses an app that asks for unified JWT auth and does not have it:
// an environment variable that is not set would leave every route open.
func (a *App) checkAuth() error {
	if a.jwtConfig != nil {
		if a.jwtVerify == nil {
			return errors.New("SetJWTAuth was given no key, so every protocol would be open: Secret is empty and none of PublicKey, Keys and JWKSURL is set")
		}
		for _, r := range a.Router.Routes {
			if r.noAuthDoc && !r.NoAuth {
				return fmt.Errorf("%s %s is marked NoAuthDoc but JWT auth asks for a token there: use NoAuth to open it", r.Method, r.Path)
			}
		}
		return nil
	}
	if a.Config.JWT.Enabled() {
		return errors.New("Config.JWT was set after New and is not in use: pass it to New or call SetJWTAuth")
	}
	if !reflect.ValueOf(a.Config.JWT).IsZero() {
		return errors.New("Config.JWT has no key, so every route would be open: Secret is empty and none of PublicKey, Keys and JWKSURL is set")
	}
	for _, r := range a.Router.Routes {
		if r.optsOut {
			return fmt.Errorf("%s %s is marked NoAuth but JWT auth is off, so every route is open: set a key in Config.JWT, or remove NoAuth", r.Method, r.Path)
		}
	}
	return nil
}
