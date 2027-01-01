package openapi

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"html"
	"maps"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/goichi-dev/goichi/internal/autodoc"
	"github.com/goichi-dev/goichi/internal/json"
)

// The bundle runs on the app's own origin, so its version and hash are fixed: a
// release of Scalar, or a CDN, cannot change what the page runs.
const (
	defaultScalarJSURL     = "https://cdn.jsdelivr.net/npm/@scalar/api-reference@1.86.2/dist/browser/standalone.js"
	defaultScalarIntegrity = "sha384-YuOZ5jIbldSgSuttNfyeouw1g/AT8JOEM2ghjtTg9JAozxF7Ut4FOSqfQXp3LU33"

	defaultSwaggerUIURL        = "https://cdn.jsdelivr.net/npm/swagger-ui-dist@5.36.0"
	defaultSwaggerJSIntegrity  = "sha384-fUpRgC19yPykTqzdrUbdAg8NTiu16NEKf9U12J+IJWCg8/1mEI8f2+PEIz60Wyd+"
	defaultSwaggerCSSIntegrity = "sha384-z/AtSaOHGn5MJ5auAHXUypohywlIWLBZo1jeGmhdpVIbCnFhxAH92cwdV41oyINc"
)

type RouteInfo struct {
	Method        string
	Path          string
	Summary       string
	Description   string
	Tags          []string
	ResponseModel any
	Responses     map[int]any
	RequestModel  any
	NoAuth        bool
	HideDoc       bool
	ContentType   string
}

type SecurityScheme string

const (
	SecurityNone   SecurityScheme = ""
	SecurityBearer SecurityScheme = "bearer" // Authorization: Bearer <token>
	SecurityAPIKey SecurityScheme = "apikey" // X-API-Key: <key>
	SecurityBasic  SecurityScheme = "basic"  // Basic Auth (username + password)
)

func GenerateSchema(title string, description string, routes []*RouteInfo, security SecurityScheme) string {
	order := []string{}
	grouped := map[string][]string{}

	globalSecurityReq := ""
	if security != SecurityNone {
		globalSecurityReq = `,"security":[{"` + string(security) + `":[]}]`
	}

	for _, r := range routes {
		openapiPath := toOpenAPIPath(r.Path)

		responsesBlock := responses(r)

		securityReq := globalSecurityReq
		if r.NoAuth {
			securityReq = `,"security":[]`
		}

		var requestBlock string
		var parametersBlock string
		if r.RequestModel != nil {
			schema, example := reflectModel(r.RequestModel)

			contentType := r.ContentType
			if contentType == "" {
				contentType = "application/json"
			}

			requestBlock = fmt.Sprintf(
				`,"requestBody":{"required":true,"content":{%s:{"schema":%s,"example":%s}}}`,
				jsonString(contentType), schema, example)

			skipHeaders := map[string]bool{}
			if security == SecurityBearer || security == SecurityBasic {
				skipHeaders["Authorization"] = true
			}
			if security == SecurityAPIKey {
				skipHeaders["X-API-Key"] = true
			}
			parametersBlock = reflectHeaderParams(r.RequestModel, skipHeaders)
		}

		// Extract and add path parameters
		pathParams := extractPathParams(r.Path)
		for _, param := range pathParams {
			pathParam := fmt.Sprintf(
				`{"name":%s,"in":"path","required":true,"description":%s,"schema":{"type":"string"}}`,
				jsonString(param), jsonString(param+" path parameter"),
			)
			if parametersBlock == "" {
				parametersBlock = pathParam
			} else {
				parametersBlock = parametersBlock + "," + pathParam
			}
		}

		if parametersBlock != "" {
			parametersBlock = `,"parameters":[` + parametersBlock + `]`
		}

		summary := r.Summary
		if summary == "" {
			summary = strings.ToUpper(r.Method) + " " + r.Path
		}

		tags := `["default"]`
		if len(r.Tags) > 0 {
			quoted := make([]string, len(r.Tags))
			for i, t := range r.Tags {
				quoted[i] = jsonString(t)
			}
			tags = "[" + strings.Join(quoted, ",") + "]"
		}

		description := ""
		if r.Description != "" {
			description = `,"description":` + jsonString(r.Description)
		}

		op := fmt.Sprintf(`%q:{"summary":%s%s,"tags":%s%s,%s%s%s}`,
			strings.ToLower(r.Method), jsonString(summary), description, tags, parametersBlock, responsesBlock, requestBlock, securityReq)

		if _, exists := grouped[openapiPath]; !exists {
			order = append(order, openapiPath)
		}
		grouped[openapiPath] = append(grouped[openapiPath], op)
	}

	pathItems := make([]string, 0, len(order))
	for _, path := range order {
		ops := grouped[path]
		pathItems = append(pathItems,
			fmt.Sprintf(`%s:{%s}`, jsonString(path), strings.Join(ops, ",")))
	}

	securitySchemes := buildSecuritySchemes(security)

	components := ""
	if securitySchemes != "" {
		components = `,"components":{"securitySchemes":{` + securitySchemes + `}}`
	}

	desc := ""
	if description != "" {
		desc = `,"description":` + jsonString(description)
	}

	return fmt.Sprintf(`{
  "openapi":"3.0.0",
  "info":{"title":%s%s,"version":"1.0.0"},
  "paths":{%s}%s
}`, jsonString(title), desc, strings.Join(pathItems, ","), components)
}

func responses(r *RouteInfo) string {
	models := map[int]any{}
	if len(r.Responses) == 0 || r.ResponseModel != nil {
		models[http.StatusOK] = r.ResponseModel
	}
	maps.Copy(models, r.Responses)
	parts := make([]string, 0, len(models))
	for _, status := range slices.Sorted(maps.Keys(models)) {
		content := ""
		if model := models[status]; model != nil {
			schema, example := reflectModel(model)
			content = fmt.Sprintf(`,"content":{"application/json":{"schema":%s,"example":%s}}`, schema, example)
		}
		parts = append(parts, fmt.Sprintf(`"%d":{"description":%s%s}`, status, jsonString(http.StatusText(status)), content))
	}
	return `"responses":{` + strings.Join(parts, ",") + `}`
}

func jsonString(s string) string {
	quoted, _ := json.Marshal(s)
	return string(quoted)
}

func buildSecuritySchemes(s SecurityScheme) string {
	switch s {
	case SecurityBearer:
		return `"bearer":{"type":"http","scheme":"bearer","bearerFormat":"JWT"}`
	case SecurityAPIKey:
		return `"apikey":{"type":"apiKey","in":"header","name":"X-API-Key"}`
	case SecurityBasic:
		return `"basic":{"type":"http","scheme":"basic"}`
	default:
		return ""
	}
}

// ScalarHTML returns the page that shows the document at specURL. An empty jsURL
// means the default CDN bundle, which the browser checks against a known hash.
func ScalarHTML(pageTitle, specURL string, darkMode bool, jsURL string) string {
	integrity := ""
	if jsURL == "" {
		jsURL = defaultScalarJSURL
		integrity = ` integrity="` + defaultScalarIntegrity + `" crossorigin="anonymous"`
	}

	// Scalar's own services, which take a copy of the API document, stay off.
	config := fmt.Sprintf(`{"darkMode":%t,"showDeveloperTools":"never","agent":{"disabled":true},"hideClientButton":true,"telemetry":false}`, darkMode)

	return fmt.Sprintf(`<!doctype html>
<html>
  <head>
    <title>%s</title>
    <meta charset="utf-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1" />
  </head>
  <body>
    <script id="api-reference" data-url="%s" data-configuration='%s'></script>
    <script src="%s"%s></script>
  </body>
</html>`, html.EscapeString(pageTitle), html.EscapeString(specURL), config, html.EscapeString(jsURL), integrity)
}

// ScalarCSP returns the Content-Security-Policy for the page ScalarHTML builds
// with the same jsURL: scripts and styles from the app and from the origin that
// serves the Scalar bundle. An empty jsURL means the default CDN bundle.
func ScalarCSP(jsURL string) string {
	if jsURL == "" {
		jsURL = defaultScalarJSURL
	}
	src := "'self'" + originOf(jsURL)
	return "default-src 'self'; script-src " + src + "; style-src " + src + " 'unsafe-inline';"
}

// SwaggerHTML returns the page that shows the document at specURL with Swagger UI,
// and the Content-Security-Policy it needs. baseURL is the folder that serves
// swagger-ui-bundle.js and swagger-ui.css; empty means a fixed version on a CDN,
// which the browser checks against known hashes.
func SwaggerHTML(pageTitle, specURL string, darkMode bool, baseURL string) (page, csp string) {
	jsCheck, cssCheck := "", ""
	if baseURL == "" {
		baseURL = defaultSwaggerUIURL
		jsCheck = ` integrity="` + defaultSwaggerJSIntegrity + `" crossorigin="anonymous"`
		cssCheck = ` integrity="` + defaultSwaggerCSSIntegrity + `" crossorigin="anonymous"`
	}
	base := html.EscapeString(strings.TrimRight(baseURL, "/"))
	class := ""
	if darkMode {
		class = ` class="dark-mode"`
	}

	// validatorUrl is a service of Swagger that reads the document: it stays off.
	spec, _ := json.Marshal(specURL)
	start := `SwaggerUIBundle({url:` + string(spec) + `,dom_id:"#swagger-ui",deepLinking:true,validatorUrl:null});`
	sum := sha256.Sum256([]byte(start))

	page = fmt.Sprintf(`<!doctype html>
<html%s>
  <head>
    <title>%s</title>
    <meta charset="utf-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1" />
    <link rel="stylesheet" href="%s/swagger-ui.css"%s />
  </head>
  <body>
    <div id="swagger-ui"></div>
    <script src="%s/swagger-ui-bundle.js"%s></script>
    <script>%s</script>
  </body>
</html>`, class, html.EscapeString(pageTitle), base, cssCheck, base, jsCheck, start)

	src := "'self'" + originOf(baseURL)
	csp = "default-src 'self'; script-src " + src + " 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'; style-src " + src + " 'unsafe-inline'; img-src 'self' data:;"
	return page, csp
}

// originOf returns " scheme://host" of an absolute http or https URL for a
// Content-Security-Policy, and "" for any other.
func originOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.ContainsAny(u.Host, " ;,'\"") {
		return ""
	}
	return " " + u.Scheme + "://" + u.Host
}

func reflectHeaderParams(model any, skip map[string]bool) string {
	t := reflect.TypeOf(model)
	if t == nil {
		return ""
	}
	if t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t.Kind() == reflect.Slice {
		t = t.Elem()
		if t.Kind() == reflect.Ptr {
			t = t.Elem()
		}
	}
	if t.Kind() != reflect.Struct {
		return ""
	}

	var params []string
	reflectHeaderParamsRecursive(t, skip, &params)
	return strings.Join(params, ",")
}

func reflectHeaderParamsRecursive(t reflect.Type, skip map[string]bool, params *[]string) {
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)

		if field.Anonymous && field.Type.Kind() == reflect.Struct {
			reflectHeaderParamsRecursive(field.Type, skip, params)
			continue
		}

		headerName := field.Tag.Get("header")
		queryName := field.Tag.Get("query")

		if headerName != "" {
			if skip[headerName] {
				continue
			}

			required := strings.Contains(field.Tag.Get("validate"), "required")
			desc := field.Tag.Get("desc")
			if desc == "" {
				desc = headerName + " header"
			}

			*params = append(*params, fmt.Sprintf(
				`{"name":%s,"in":"header","required":%v,"description":%s,"schema":{"type":"string"}}`,
				jsonString(headerName), required, jsonString(desc),
			))
		}

		if queryName != "" {
			required := strings.Contains(field.Tag.Get("validate"), "required")
			desc := field.Tag.Get("desc")
			if desc == "" {
				desc = queryName + " parameter"
			}

			*params = append(*params, fmt.Sprintf(
				`{"name":%s,"in":"query","required":%v,"description":%s,"schema":{"type":"string"}}`,
				jsonString(queryName), required, jsonString(desc),
			))
		}
	}
}

func extractPathParams(path string) []string {
	var params []string
	parts := strings.Split(path, "/")
	for _, p := range parts {
		if strings.HasPrefix(p, ":") {
			params = append(params, p[1:])
		} else if strings.HasPrefix(p, "*") {
			params = append(params, p[1:])
		}
	}
	return params
}

func toOpenAPIPath(path string) string {
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if strings.HasPrefix(p, ":") {
			parts[i] = "{" + p[1:] + "}"
		} else if strings.HasPrefix(p, "*") {
			parts[i] = "{" + p[1:] + "}"
		}
	}
	return strings.Join(parts, "/")
}

func reflectModel(model any) (schema string, example string) {
	if model == nil {
		return `{"type":"object"}`, `{}`
	}
	if models, ok := model.(autodoc.AnyOf); ok {
		schemas := make([]string, len(models))
		for i, m := range models {
			schemas[i], _ = reflectModel(m)
		}
		_, example = reflectModel(models[0])
		return `{"anyOf":[` + strings.Join(schemas, ",") + `]}`, example
	}
	t := reflect.TypeOf(model)
	v := reflect.ValueOf(model)
	return reflectField(t, v, "", nil)
}

func reflectStruct(t reflect.Type, v reflect.Value, inside []reflect.Type) (schema string, example string) {
	var schemaProps []string
	var exampleProps []string
	var required []string

	reflectStructRecursive(t, v, &schemaProps, &exampleProps, &required, append(inside, t))

	req := ""
	if len(required) > 0 {
		req = fmt.Sprintf(`,"required":[%s]`, strings.Join(required, ","))
	}

	schema = fmt.Sprintf(`{"type":"object","properties":{%s}%s}`,
		strings.Join(schemaProps, ","), req)
	example = fmt.Sprintf(`{%s}`, strings.Join(exampleProps, ","))
	return
}

func reflectStructRecursive(t reflect.Type, v reflect.Value, schemaProps, exampleProps, required *[]string, inside []reflect.Type) {
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		fv := v.Field(i)

		if field.Anonymous && field.Type.Kind() == reflect.Struct {
			reflectStructRecursive(field.Type, fv, schemaProps, exampleProps, required, inside)
			continue
		}

		if field.Tag.Get("header") != "" || field.Tag.Get("query") != "" || field.Tag.Get("param") != "" {
			continue
		}

		jsonName := field.Tag.Get("json")
		if jsonName == "" {
			jsonName = field.Name
		} else {
			jsonName = strings.Split(jsonName, ",")[0]
		}
		if jsonName == "-" {
			continue
		}

		if strings.Contains(field.Tag.Get("validate"), "required") {
			*required = append(*required, jsonString(jsonName))
		}

		desc := field.Tag.Get("desc")
		fieldSchema, fieldExample := reflectField(field.Type, fv, desc, inside)
		*schemaProps = append(*schemaProps, jsonString(jsonName)+":"+fieldSchema)
		*exampleProps = append(*exampleProps, jsonString(jsonName)+":"+fieldExample)
	}
}

// reflectField describes a value of type t. A struct inside itself is an object without
// its fields, or there would be no end.
func reflectField(t reflect.Type, v reflect.Value, desc string, inside []reflect.Type) (schema, example string) {
	if t.Kind() == reflect.Ptr {
		t = t.Elem()
		if v.IsValid() && !v.IsNil() {
			v = v.Elem()
		} else {
			v = reflect.New(t).Elem()
		}
	}

	descPart := ""
	if desc != "" {
		descPart = `,"description":` + jsonString(desc)
	}

	switch t.Kind() {
	case reflect.String:
		val := ""
		if v.IsValid() && v.Kind() == reflect.String && v.String() != "" {
			val = v.String()
		} else {
			val = exampleStringFor(strings.ToLower(t.Name()))
		}
		schema = fmt.Sprintf(`{"type":"string"%s}`, descPart)
		example = jsonString(val)

	case reflect.Bool:
		val := false
		if v.IsValid() && v.Kind() == reflect.Bool {
			val = v.Bool()
		}
		schema = fmt.Sprintf(`{"type":"boolean"%s}`, descPart)
		example = fmt.Sprintf("%v", val)

	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		val := int64(0)
		if v.IsValid() {
			val = v.Int()
		}
		schema = fmt.Sprintf(`{"type":"integer"%s}`, descPart)
		example = fmt.Sprintf("%d", val)

	case reflect.Float32, reflect.Float64:
		val := float64(0)
		if v.IsValid() && !math.IsNaN(v.Float()) && !math.IsInf(v.Float(), 0) {
			val = v.Float()
		}
		schema = fmt.Sprintf(`{"type":"number"%s}`, descPart)
		example = fmt.Sprintf("%g", val)

	case reflect.Slice:
		itemT := t.Elem()
		itemSchema, itemExample := reflectField(itemT, reflect.New(itemT).Elem(), "", inside)
		schema = fmt.Sprintf(`{"type":"array","items":%s%s}`, itemSchema, descPart)
		example = fmt.Sprintf(`[%s]`, itemExample)

	case reflect.Struct:
		if slices.Contains(inside, t) {
			return `{"type":"object"}`, `{}`
		}
		s, e := reflectStruct(t, v, inside)
		schema = s
		example = e

	case reflect.Map:
		itemT := t.Elem()
		itemSchema, itemExample := reflectField(itemT, reflect.New(itemT).Elem(), "", inside)
		schema = fmt.Sprintf(`{"type":"object","additionalProperties":%s%s}`, itemSchema, descPart)
		if v.IsValid() && v.Kind() == reflect.Map && v.Len() > 0 {
			var parts []string
			iter := v.MapRange()
			for iter.Next() {
				k := iter.Key()
				mv := iter.Value()
				if k.Kind() == reflect.String {
					_, valExample := reflectField(mv.Type(), mv, "", inside)
					parts = append(parts, jsonString(k.String())+":"+valExample)
				}
			}
			example = fmt.Sprintf("{%s}", strings.Join(parts, ","))
		} else {
			example = fmt.Sprintf(`{"key":%s}`, itemExample)
		}

	default:
		schema = fmt.Sprintf(`{"type":"string"%s}`, descPart)
		example = `""`
	}

	return
}

func exampleStringFor(name string) string {
	switch name {
	case "email":
		return "user@example.com"
	case "name":
		return "kurosaki ichigo"
	case "password":
		return "••••••••"
	case "phone":
		return "+66812345678"
	case "url", "image", "avatar":
		return "https://example.com/image.png"
	case "token":
		return "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9..."
	default:
		return "string"
	}
}
