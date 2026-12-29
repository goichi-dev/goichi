//go:build js && wasm

package webpush

import (
	"context"

	"github.com/goichi-dev/goichi/workers"
)

type client struct{ http *workers.Client }

func newClient(cfg Config) client {
	return client{workers.NewClient(workers.ClientConfig{
		AllowHosts: cfg.AllowHosts, AllowNetworks: cfg.AllowNetworks, Timeout: cfg.Timeout, MaxResponseSize: maxAnswer,
	})}
}

func (c client) post(ctx context.Context, url string, header map[string]string, body []byte) (int, []byte, error) {
	res, err := c.http.Do(ctx, &workers.Request{Method: "POST", URL: url, Header: header, Body: body})
	if err != nil {
		return 0, nil, err
	}
	return res.Status, res.Body, nil
}
