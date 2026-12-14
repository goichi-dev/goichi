// Package formbody writes a multipart form fasthttp has read back into a body.
// fasthttp keeps only the form of a multipart body it reads with the request
// and writes it again with the sender's boundary, which fails when a value or
// a file holds that boundary: Request.Body then returns the error message.
package formbody

import (
	"bytes"
	"mime"
	"mime/multipart"

	"github.com/valyala/fasthttp"
)

// Write returns form as a multipart body with a random boundary of its own,
// and the Content-Type that names it.
func Write(form *multipart.Form) ([]byte, string, error) {
	var body bytes.Buffer
	boundary := multipart.NewWriter(nil).Boundary()
	if err := fasthttp.WriteMultipartForm(&body, form, boundary); err != nil {
		return nil, "", err
	}
	return body.Bytes(), mime.FormatMediaType("multipart/form-data", map[string]string{"boundary": boundary}), nil
}
