package middleware

var (
	keyAcceptEncoding  = []byte("Accept-Encoding")
	keyContentEncoding = []byte("Content-Encoding")
	keyETag            = []byte("Etag")
	keyIfNoneMatch     = []byte("If-None-Match")
	keyOrigin          = []byte("Origin")
	keyRequestMethod   = []byte("Access-Control-Request-Method")
	keyRequestID       = []byte("X-Request-Id")
)
