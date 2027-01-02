// Package apitest checks answers against the API spec, so the server cannot drift
// from what the app's generated client expects.
package apitest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/api"
	"github.com/sangh-social/monolith-backend/internal/platform/httpx"
)

type contract struct {
	spec   *openapi3.T
	router routers.Router
}

var load = sync.OnceValues(func() (contract, error) {
	spec, err := api.GetSpec()
	if err != nil {
		return contract{}, err
	}
	spec.Servers = nil // match on the path alone
	router, err := gorillamux.NewRouter(spec)
	return contract{spec, router}, err
})

// Times always have exactly three decimals (topic 11). Go drops trailing zeros by
// default, so this catches a time that is written the usual way.
var timestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`)

// Require fails the test unless res is an answer the spec allows for req. The body
// can still be read afterwards.
func Require(t testing.TB, req *http.Request, res *http.Response) {
	t.Helper()
	require.NoError(t, Check(req, res), "%s %s answered %d", req.Method, req.URL.Path, res.StatusCode)
	if res.StatusCode < http.StatusBadRequest {
		c, err := load()
		require.NoError(t, err)
		route, _, err := c.router.FindRoute(req)
		require.NoError(t, err)
		tested.Store(route.Operation.OperationID, true)
	}
}

// tested holds the operationIds that Require has seen succeed.
var tested sync.Map

// Untested lists the operations in the spec that no test in this process has called
// with success. Refused requests do not count, because one loop can send those to
// every operation.
func Untested() ([]string, error) {
	c, err := load()
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, item := range c.spec.Paths.Map() {
		for _, op := range item.Operations() {
			if _, ok := tested.Load(op.OperationID); !ok {
				missing = append(missing, op.OperationID)
			}
		}
	}
	slices.Sort(missing)
	return missing, nil
}

// Check compares the status, headers and body of res with the spec. A path outside
// the spec must still be a proper error.
func Check(req *http.Request, res *http.Response) error {
	c, err := load()
	if err != nil {
		return err
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if err := res.Body.Close(); err != nil {
		return err
	}
	res.Body = io.NopCloser(bytes.NewReader(body))

	options := []openapi3.SchemaValidationOption{
		httpx.StringFormats(),
		openapi3.WithStringFormatValidator("date-time", openapi3.NewCallbackValidator(func(s string) error {
			if !timestamp.MatchString(s) {
				return errors.New("needs UTC and three decimals, as in 2026-12-03T10:00:00.123Z")
			}
			return nil
		})),
	}
	route, params, err := c.router.FindRoute(req)
	if err != nil {
		if res.StatusCode < http.StatusBadRequest {
			return fmt.Errorf("the spec has no %s %s", req.Method, req.URL.Path)
		}
		value, err := decode(body)
		if err != nil {
			return err
		}
		return c.spec.Components.Schemas["Error"].Value.VisitJSON(value, append(options, openapi3.VisitAsResponse())...)
	}
	return openapi3filter.ValidateResponse(req.Context(), &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route},
		Status:                 res.StatusCode,
		Header:                 res.Header,
		Body:                   io.NopCloser(bytes.NewReader(body)),
		Options: &openapi3filter.Options{
			IncludeResponseStatus:   true,
			MultiError:              true,
			SchemaValidationOptions: options,
		},
	})
}

func decode(body []byte) (any, error) {
	var value any
	err := json.Unmarshal(body, &value)
	return value, err
}
