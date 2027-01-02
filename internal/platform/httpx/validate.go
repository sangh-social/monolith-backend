package httpx

import (
	"errors"
	"fmt"
	"maps"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/adaptor"
	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"

	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
)

const (
	// validatedBody is where the generated code looks for the body that was
	// checked, so it does not decode the request a second time.
	validatedBody = "x-oapi-codegen-validated-body"

	// headerIdempotencyKey has its own error code when it is missing.
	headerIdempotencyKey = "Idempotency-Key"

	maxFields    = 50 // bad fields listed in one answer
	maxFieldName = 64 // bytes of an unknown field's name, which the client chose
)

// matched is the key in c.Locals for the operation a request was matched to.
type matched struct{}

type operation struct {
	id   string // operationId, such as registerDevice
	path string // as a Fiber route: /me/devices/:id
}

type badField struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

var pathParam = regexp.MustCompile(`\{(\w+)\}`)

// Validate checks every request against the API spec, before any handler. A path
// or method the spec does not have is a 404. A bad request gets a 400 that lists
// every bad field, in our words: the library's text is never sent.
//
// Operations the spec secures go through check first, so a request without a valid
// session gets its 401 and learns nothing about its fields.
func Validate(spec *openapi3.T, check CheckSession) (fiber.Handler, error) {
	// Match on the path alone, whatever host the request came to.
	local := *spec
	local.Servers = nil
	router, err := gorillamux.NewRouter(&local)
	if err != nil {
		return nil, fmt.Errorf("read the API spec: %w", err)
	}
	options := &openapi3filter.Options{
		MultiError:         true,
		KeepValidatedValue: true,
		// check does this, before the library looks at the request.
		AuthenticationFunc:      openapi3filter.NoopAuthenticationFunc,
		SchemaValidationOptions: []openapi3.SchemaValidationOption{StringFormats()},
	}
	return func(c fiber.Ctx) error {
		r, err := adaptor.ConvertRequest(c, false)
		if err != nil {
			return unreadable(err)
		}
		route, params, err := router.FindRoute(r)
		if err != nil {
			return apperr.NotFound()
		}
		op := operation{
			id:   operationID(route.Operation.OperationID),
			path: pathParam.ReplaceAllString(route.Path, ":$1"),
		}
		c.Locals(matched{}, op)
		if secured(&local, route.Operation) {
			ctx, err := check(c.Context(), op.id, bearerToken(c))
			if err != nil {
				return err
			}
			c.SetContext(ctx)
		}

		err = openapi3filter.ValidateRequest(c.Context(), &openapi3filter.RequestValidationInput{
			Request: r, PathParams: params, Route: route, Options: options,
		})
		if err != nil {
			if err := invalid(err); err != nil {
				return err
			}
		} else if body, ok := r.Body.(interface{ ValidatedValue() any }); ok {
			c.Locals(validatedBody, body.ValidatedValue())
		}
		return c.Next()
	}, nil
}

// operationID undoes the capital that oapi-codegen gives each operationId in the
// spec it embeds, so logs use the name in the spec.
func operationID(id string) string { return strings.ToLower(id[:1]) + id[1:] }

// StringFormats adds the formats the library knows by name but does not check.
func StringFormats() openapi3.SchemaValidationOption {
	return openapi3.WithStringFormatValidators(map[string]openapi3.StringFormatValidator{
		"email": openapi3.NewCallbackValidator(func(s string) error {
			// The service trims spaces, so they are fine here. Comparing refuses
			// "Asha <asha@example.com>", which the parser accepts.
			s = strings.TrimSpace(s)
			if a, err := mail.ParseAddress(s); err != nil || a.Address != s {
				return errors.New("not an email address")
			}
			return nil
		}),
		"uuid": openapi3.NewCallbackValidator(func(s string) error {
			// The length refuses the other forms Parse reads, such as {…}.
			if _, err := uuid.Parse(s); err != nil || len(s) != 36 {
				return errors.New("not a UUID")
			}
			return nil
		}),
	})
}

// invalid turns the library's error into the client's. It returns nil when every
// problem goes away once the text is trimmed.
func invalid(err error) error {
	var p problems
	p.add(err, "")
	switch {
	case p.message != "":
		return apperr.Invalid("invalid_input", p.message)
	case len(p.fields) > 0:
		code, message := "invalid_input", "Some fields are not valid."
		if p.noKey {
			code, message = "idempotency_key_required", "The Idempotency-Key header is required."
		}
		return apperr.Invalid(code, message).
			WithDetails(map[string]any{"fields": p.fields[:min(len(p.fields), maxFields)]})
	default:
		return nil
	}
}

// problems collects what is wrong with one request.
type problems struct {
	fields  []badField
	seen    map[string]bool // fields already in the list
	listed  map[string]bool // objects whose unknown fields are in the list
	noKey   bool            // the Idempotency-Key header is missing
	message string          // set when the whole body is unusable
}

// add walks the tree of errors. param is the parameter it is about, if any.
func (p *problems) add(err error, param string) {
	switch e := err.(type) { //nolint:errorlint // the tree is walked level by level
	case openapi3.MultiError:
		for _, one := range e {
			p.add(one, param)
		}
	case *openapi3filter.RequestError:
		p.addRequest(e)
	case *openapi3.SchemaError:
		p.addSchema(e, param)
	default:
		if param != "" {
			p.field(param, "is not valid")
			return
		}
		p.message = "The request is not valid."
	}
}

func (p *problems) addRequest(e *openapi3filter.RequestError) {
	var schema *openapi3.SchemaError
	var many openapi3.MultiError
	switch {
	case e.Parameter != nil && errors.Is(e.Err, openapi3filter.ErrInvalidRequired):
		p.noKey = p.noKey || strings.EqualFold(e.Parameter.Name, headerIdempotencyKey)
		p.field(e.Parameter.Name, "is required")
	case e.Parameter != nil:
		p.add(e.Err, e.Parameter.Name)
	case errors.As(e.Err, &many), errors.As(e.Err, &schema):
		p.add(e.Err, "")
	case errors.Is(e.Err, openapi3filter.ErrInvalidRequired):
		p.message = "The request needs a body."
	case e.Err == nil: // the only body problem without a cause
		p.message = "Send the body as JSON, with Content-Type: application/json."
	default:
		p.message = "The body is not valid JSON."
	}
}

func (p *problems) addSchema(e *openapi3.SchemaError, param string) {
	name := strings.Join(e.JSONPointer(), ".")
	if param != "" {
		name = param
	}
	if e.SchemaField == "properties" {
		p.unknown(e, name)
		return
	}
	if e.SchemaField == "maxLength" && fits(e) {
		return
	}
	if name == "" {
		name = "body"
	}
	p.field(name, reason(e))
}

// unknown lists the fields of one object that the spec does not have. The library
// reports each one separately, without its name, so one report covers them all:
// going through the object for every report would let a large body stall the server.
func (p *problems) unknown(e *openapi3.SchemaError, object string) {
	if p.listed[object] {
		return
	}
	if p.listed == nil {
		p.listed = map[string]bool{}
	}
	p.listed[object] = true
	values, _ := e.Value.(map[string]any)
	for _, k := range slices.Sorted(maps.Keys(values)) {
		if e.Schema.Properties[k] != nil {
			continue
		}
		if object != "" {
			k = object + "." + k
		}
		p.field(k[:min(len(k), maxFieldName)], "is not a known field")
	}
}

func (p *problems) field(name, reason string) {
	if p.seen[name] {
		return // one reason for each field is enough
	}
	if p.seen == nil {
		p.seen = map[string]bool{}
	}
	p.seen[name] = true
	p.fields = append(p.fields, badField{name, reason})
}

// fits reports whether text is short enough once cleaned up as the services do:
// trimmed, and with each accented letter as one character (NFC).
func fits(e *openapi3.SchemaError) bool {
	s, ok := e.Value.(string)
	if !ok {
		return false
	}
	length := utf8.RuneCountInString(norm.NFC.String(strings.TrimSpace(s)))
	return uint64(length) <= *e.Schema.MaxLength //nolint:gosec // a length is never negative
}

// reason says what is wrong with a value, without repeating it.
func reason(e *openapi3.SchemaError) string {
	s := e.Schema
	switch e.SchemaField {
	case "required":
		return "is required"
	case "nullable":
		return "must not be null"
	case "type":
		return "must be " + typeName(s)
	case "minLength":
		if s.MinLength == 1 {
			return "must not be empty"
		}
		return fmt.Sprintf("must be at least %d characters", s.MinLength)
	case "maxLength":
		return fmt.Sprintf("must be at most %d characters", *s.MaxLength)
	case "minimum":
		return fmt.Sprintf("must be at least %v", *s.Min)
	case "maximum":
		return fmt.Sprintf("must be at most %v", *s.Max)
	case "minItems":
		return fmt.Sprintf("must have at least %d items", s.MinItems)
	case "maxItems":
		return fmt.Sprintf("must have at most %d items", *s.MaxItems)
	case "minProperties":
		return fmt.Sprintf("must have at least %d field", s.MinProps)
	case "enum":
		allowed := make([]string, len(s.Enum))
		for i, v := range s.Enum {
			allowed[i] = fmt.Sprint(v)
		}
		return "must be one of: " + strings.Join(allowed, ", ")
	case "format":
		switch s.Format {
		case "email":
			return "must be an email address"
		case "uuid":
			return "must be a UUID"
		}
	}
	return "has the wrong format"
}

func typeName(s *openapi3.Schema) string {
	switch {
	case s.Type.Is(openapi3.TypeString):
		return "text"
	case s.Type.Is(openapi3.TypeBoolean):
		return "true or false"
	case s.Type.Is(openapi3.TypeInteger):
		return "a whole number"
	case s.Type.Is(openapi3.TypeNumber):
		return "a number"
	case s.Type.Is(openapi3.TypeArray):
		return "a list"
	default:
		return "an object"
	}
}
