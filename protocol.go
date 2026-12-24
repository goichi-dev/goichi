package goichi

import (
	"context"
	"errors"
	"fmt"
	"github.com/goichi-dev/goichi/protocol"
)

func (a *App) GetProtocols() *protocol.ProtocolRegistry {
	return a.Registry
}

// StartAllProtocols starts every registered protocol that has a port of its own
// and joins the errors of those that could not start. None starts when JWT auth
// was asked for without a key.
func (a *App) StartAllProtocols(ctx context.Context) error {
	if err := a.checkAuth(); err != nil {
		return err
	}
	var errs []error
	var started []protocol.ProtocolHandler
	for name, handler := range a.Registry.GetAll() {
		if a.Config.Server.EnablePortMultiplexing {
			// Skip protocols that are mounted as HTTP handlers on the main router
			// because they are handled by the main fasthttp server.
			_, isFastHTTP := handler.(protocol.FastHTTPHandlerAware)
			_, isHTTP := handler.(protocol.HTTPHandlerAware)
			if isFastHTTP || isHTTP {
				continue
			}
		}
		if err := handler.Start(ctx); err != nil {
			errs = append(errs, fmt.Errorf("failed to start protocol %s: %w", name, err))
			continue
		}
		started = append(started, handler)
	}
	a.warnUncovered(started)
	return errors.Join(errs...)
}

// StartProtocols starts the protocols with these names, as StartAllProtocols does.
func (a *App) StartProtocols(ctx context.Context, names ...string) error {
	if err := a.checkAuth(); err != nil {
		return err
	}
	for _, name := range names {
		handler := a.Registry.Get(name)
		if handler == nil {
			return fmt.Errorf("protocol not found: %s", name)
		}
		if err := handler.Start(ctx); err != nil {
			return err
		}
		a.warnUncovered([]protocol.ProtocolHandler{handler})
	}
	return nil
}

func (a *App) StopAllProtocols(ctx context.Context) error {
	return a.Registry.StopAll(ctx)
}
