module github.com/goichi-dev/goichi

go 1.27.5

require (
	github.com/99designs/gqlgen v0.17.98
	github.com/eclipse/paho.mqtt.golang v1.5.2
	github.com/fasthttp/websocket v1.5.12
	github.com/goccy/go-json v0.12.0
	github.com/golang-jwt/jwt/v5 v5.4.0
	github.com/mochi-mqtt/server/v2 v2.7.9
	github.com/soheilhy/cmux v0.1.5
	github.com/valyala/fasthttp v1.84.0
	github.com/vektah/gqlparser/v2 v2.5.67
	golang.org/x/sys v0.51.0
	google.golang.org/grpc v1.86.0
)

require (
	github.com/agnivade/levenshtein v1.2.2 // indirect
	github.com/coder/websocket v1.8.16 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/gorilla/websocket v1.5.4-0.20250319132907-e064f32e3674 // indirect
	github.com/hashicorp/golang-lru/v2 v2.0.7 // indirect
	github.com/klauspost/compress v1.21.0 // indirect
	github.com/molecule-man/go-brrr v1.3.2-0.20261101111244-7f3bd1ff320b // indirect
	github.com/rs/xid v1.6.0 // indirect
	github.com/savsgio/gotils v0.0.0-20250924091648-bce9a52d7761 // indirect
	github.com/sosodev/duration v1.4.0 // indirect
	github.com/valyala/bytebufferpool v1.0.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261208174415-ec42e8b014cb // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

// One request's data could reach another through a typed handler's input.
retract v0.24.1
