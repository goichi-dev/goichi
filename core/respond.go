package core

const (
	contentText = "text/plain; charset=utf-8"
	contentHTML = "text/html; charset=utf-8"
)

// Map is shorthand for a JSON object built by hand.
type Map = map[string]any

// Text writes s as plain text.
func (c *Context) Text(s string) error {
	if c.refused {
		return c.statusError()
	}
	c.RequestCtx.SetContentType(contentText)
	c.RequestCtx.SetBodyString(s)
	return nil
}

// HTML writes s as a page. Nothing in s is escaped: build it with
// html/template when any part of it comes from a user.
func (c *Context) HTML(s string) error {
	if c.refused {
		return c.statusError()
	}
	c.RequestCtx.SetContentType(contentHTML)
	c.RequestCtx.SetBodyString(s)
	return nil
}

// Bytes writes b with the given content type, or application/octet-stream when
// it is empty. Do not take the type from the request: "text/html" would turn
// b into a page of your site. To send an upload back, use SendFile or Download.
func (c *Context) Bytes(contentType string, b []byte) error {
	if c.refused {
		return c.statusError()
	}
	if contentType == "" {
		contentType = octetStream
	}
	c.RequestCtx.SetContentType(contentType)
	c.RequestCtx.SetBody(b)
	return nil
}

// SetHeader sets a response header, replacing any value it had.
func (c *Context) SetHeader(key, value string) {
	c.RequestCtx.Response.Header.Set(key, value)
}

// Method returns the request method, such as "GET".
func (c *Context) Method() string {
	return string(c.RequestCtx.Method())
}

// Path returns the request path, decoded and without the query string.
func (c *Context) Path() string {
	return string(c.RequestCtx.Path())
}

// Body returns the request body as it was sent. The bytes are reused once the
// handler returns: copy them to keep them longer. A multipart body is kept as
// its form only and written out again here, which fails when a value holds the
// boundary: read a form with FormValue, FormFile or Bind.
func (c *Context) Body() []byte {
	return c.RequestCtx.PostBody()
}

// Queries returns every URL query parameter. A parameter given more than once
// keeps its first value, the one Query returns.
func (c *Context) Queries() map[string]string {
	args := c.RequestCtx.QueryArgs()
	m := make(map[string]string, args.Len())
	for k, v := range args.All() {
		if _, ok := m[string(k)]; !ok {
			m[string(k)] = string(v)
		}
	}
	return m
}

// FormValue returns a field of a submitted form, urlencoded or multipart, or
// the empty string. Unlike its namesake in net/http it never looks at the URL,
// so a link cannot fill in for a form field.
func (c *Context) FormValue(key string) string {
	ct := c.RequestCtx.Request.Header.ContentType()
	if hasMediaType(ct, "multipart/form-data") {
		form, err := c.RequestCtx.MultipartForm()
		if err != nil || len(form.Value[key]) == 0 {
			return ""
		}
		return form.Value[key][0]
	}
	return string(c.RequestCtx.PostArgs().Peek(key))
}
