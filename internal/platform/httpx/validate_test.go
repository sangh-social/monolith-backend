package httpx

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

const testSpec = `
openapi: 3.0.3
info: {title: test, version: 1.0.0}
paths:
  /things/{id}:
    put:
      operationId: putThing
      parameters:
        - {name: id, in: path, required: true, schema: {type: string, format: uuid}}
        - {name: limit, in: query, schema: {type: integer, minimum: 1, maximum: 50}}
        - {name: Idempotency-Key, in: header, schema: {type: string, maxLength: 5}}
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              additionalProperties: false
              minProperties: 1
              properties:
                name: {type: string, minLength: 1, maxLength: 5}
                nonce: {type: string, minLength: 3}
                email: {type: string, format: email}
                code: {type: string, pattern: "^[0-9]{6}$"}
                kind: {type: string, enum: [club, team]}
                on: {type: boolean}
                place:
                  type: object
                  additionalProperties: false
                  required: [city]
                  properties: {city: {type: string}}
                tags: {type: array, maxItems: 2, items: {type: string}}
      responses: {"204": {description: ok}}
`

const goodID = "0192f3a1-7c4e-7b21-9d53-2f6a8c1e4b70"

// newValidated answers with the body the generated code would read.
func newValidated(t *testing.T) server {
	t.Helper()
	spec, err := openapi3.NewLoader().LoadFromData([]byte(testSpec))
	require.NoError(t, err)
	validate, err := Validate(spec, nil)
	require.NoError(t, err)
	s := newServer()
	s.Use(validate)
	s.Put("/things/:id", func(c fiber.Ctx) error {
		if body := c.Locals("x-oapi-codegen-validated-body"); body != nil {
			return c.JSON(body)
		}
		return c.Send(c.Body())
	})
	return s
}

func (s server) put(t *testing.T, path, contentType, body string, headers map[string]string) response {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, path, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := s.Test(req)
	require.NoError(t, err)
	return read(t, res)
}

func reasons(t *testing.T, res response) map[string]string {
	t.Helper()
	require.Equal(t, http.StatusBadRequest, res.status, res.raw)
	require.Equal(t, "invalid_input", res.error.Code)
	raw, err := json.Marshal(res.error.Details["fields"])
	require.NoError(t, err)
	var fields []badField
	require.NoError(t, json.Unmarshal(raw, &fields))
	got := map[string]string{}
	for _, f := range fields {
		require.NotContains(t, got, f.Field, "each field is listed once")
		got[f.Field] = f.Reason
	}
	return got
}

func TestValidateListsEveryBadField(t *testing.T) {
	t.Parallel()
	s := newValidated(t)
	res := s.put(t, "/things/hunter2?limit=99", "application/json", `{
		"name": "hunter2", "nonce": "h2", "email": "hunter2@", "code": "hunter2", "kind": "hunter2",
		"on": "hunter2", "place": {"hunter2key": 1}, "tags": ["hunter2", 5, "x"], "extra": "hunter2"
	}`, map[string]string{"Idempotency-Key": "hunter2"})
	require.Equal(t, map[string]string{
		"id":               "must be a UUID",
		"limit":            "must be at most 50",
		"Idempotency-Key":  "must be at most 5 characters",
		"name":             "must be at most 5 characters",
		"nonce":            "must be at least 3 characters",
		"email":            "must be an email address",
		"code":             "has the wrong format",
		"kind":             "must be one of: club, team",
		"on":               "must be true or false",
		"place.city":       "is required",
		"place.hunter2key": "is not a known field",
		"tags":             "must have at most 2 items",
		"tags.1":           "must be text",
		"extra":            "is not a known field",
	}, reasons(t, res))

	raw := strings.ReplaceAll(res.raw, "hunter2key", "")
	require.NotContains(t, raw, "hunter2", "values are never repeated")
	require.NotContains(t, s.logs.String(), "hunter2")
	lines := s.lines(t)
	require.Len(t, lines, 1)
	require.Equal(t, "putThing", lines[0]["operation"])
	require.Equal(t, "/things/:id", lines[0]["path"])
}

func TestValidateOneField(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ body, field, reason string }{
		"empty":           {`{"name":""}`, "name", "must not be empty"},
		"null":            {`{"name":null}`, "name", "must not be null"},
		"no fields":       {`{}`, "body", "must have at least 1 field"},
		"not an object":   {`[1]`, "body", "must be an object"},
		"display name":    {`{"email":"Asha <a@example.com>"}`, "email", "must be an email address"},
		"6 emoji":         {`{"name":"😀😀😀😀😀😀"}`, "name", "must be at most 5 characters"},
		"wrong case":      {`{"Name":"a"}`, "Name", "is not a known field"},
		"long field name": {`{"` + strings.Repeat("k", 500) + `":1}`, strings.Repeat("k", 64), "is not a known field"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := newValidated(t).put(t, "/things/"+goodID, "application/json", tc.body, nil)
			require.Equal(t, map[string]string{tc.field: tc.reason}, reasons(t, res))
		})
	}
}

func TestValidateAccepts(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"plain":                    `{"name":"asha","on":true}`,
		"5 emoji":                  `{"name":"😀😀😀😀😀"}`,
		"spaces the service trims": `{"name":"  asha  "}`,
		"accents as two parts":     "{\"name\":\"e\u0301e\u0301e\u0301e\u0301e\u0301\"}",
		"spaces around an email":   `{"email":" asha@example.com "}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := newValidated(t).put(t, "/things/"+goodID+"?limit=50", "application/json; charset=utf-8", body, nil)
			require.Equal(t, http.StatusOK, res.status, res.raw)
			require.JSONEq(t, body, res.raw, "the handler gets the body unchanged")
		})
	}
}

func TestValidateUnusableBody(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ contentType, body, message string }{
		"missing":     {"application/json", "", "The request needs a body."},
		"broken JSON": {"application/json", `{"name": hunter2`, "The body is not valid JSON."},
		"form":        {"application/x-www-form-urlencoded", "name=hunter2", "Send the body as JSON, with Content-Type: application/json."},
		"no type":     {"", `{"name":"hunter2"}`, "Send the body as JSON, with Content-Type: application/json."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := newValidated(t).put(t, "/things/"+goodID, tc.contentType, tc.body, nil)
			require.Equal(t, http.StatusBadRequest, res.status)
			require.Equal(t, "invalid_input", res.error.Code)
			require.Equal(t, tc.message, res.error.Message)
			require.Nil(t, res.error.Details)
			require.NotContains(t, res.raw, "hunter2")
		})
	}
}

// A body full of unknown fields must be refused quickly: going through all of them
// for each one took minutes at this size.
func TestValidateLimitsTheList(t *testing.T) {
	t.Parallel()
	many := map[string]int{}
	for i := range 60_000 {
		many["k"+strconv.Itoa(i)] = i
	}
	body, err := json.Marshal(many)
	require.NoError(t, err)
	s := newValidated(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/things/"+goodID, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	httpRes, err := s.Test(req, fiber.TestConfig{Timeout: 15 * time.Second})
	require.NoError(t, err)
	require.Len(t, reasons(t, read(t, httpRes)), maxFields)
}

func TestValidateUnknownRoute(t *testing.T) {
	t.Parallel()
	s := newValidated(t)
	for _, req := range [][2]string{{http.MethodPut, "/secret"}, {http.MethodGet, "/things/" + goodID}} {
		res := s.do(t, req[0], req[1], nil)
		require.Equal(t, http.StatusNotFound, res.status)
		require.Equal(t, "not_found", res.error.Code)
	}
	require.NotContains(t, s.logs.String(), "secret")
	require.NotContains(t, s.logs.String(), "operation")
}

func TestMissingIdempotencyKey(t *testing.T) {
	t.Parallel()
	spec, err := openapi3.NewLoader().LoadFromData([]byte(strings.Replace(testSpec,
		"{name: Idempotency-Key, in: header,", "{name: Idempotency-Key, in: header, required: true,", 1)))
	require.NoError(t, err)
	validate, err := Validate(spec, nil)
	require.NoError(t, err)
	s := newServer()
	s.Use(validate)
	s.Put("/things/:id", func(c fiber.Ctx) error { return c.SendStatus(http.StatusNoContent) })

	res := s.put(t, "/things/"+goodID, "application/json", `{"name":"toolong"}`, nil)
	require.Equal(t, http.StatusBadRequest, res.status)
	require.Equal(t, "idempotency_key_required", res.error.Code)
	require.Len(t, res.error.Details["fields"], 2, "the other bad fields are still listed")

	res = s.put(t, "/things/"+goodID, "application/json", `{"name":"tea"}`, map[string]string{"Idempotency-Key": "k"})
	require.Equal(t, http.StatusNoContent, res.status)
}
