// Package graphqlx is the GraphQL transport. It posts operations over HTTP
// through the same pooled, host-checked client as plain HTTP, so AllowHost,
// the dial control and the refusal counter behave exactly like httpx.
package graphqlx

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/lumiocraft/classload/internal/httpx"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

// Transport implements proto.Transport for "graphql".
type Transport struct {
	http *httpx.Transport
}

// New builds the transport on the same options as the HTTP pool.
func New(o httpx.Options) *Transport { return &Transport{http: httpx.New(o)} }

func (t *Transport) Name() string { return "graphql" }

type gqlError struct {
	Message string `json:"message"`
}

type gqlResponse struct {
	Errors []gqlError `json:"errors"`
}

// Do runs one (already interpolated) GraphQL step.
func (t *Transport) Do(ctx context.Context, s *proto.Session, base string, step spec.Step) proto.Response {
	var r proto.Response
	g := step.GraphQL
	if g == nil {
		return fail(r, metrics.ErrNetwork, "step has no graphql section")
	}
	path := g.Path
	if path == "" {
		path = "/graphql"
	}
	payload := map[string]any{"query": g.Query}
	if g.OperationName != "" {
		payload["operationName"] = g.OperationName
	}
	if len(g.Variables) > 0 {
		vars := map[string]any{}
		for k, v := range g.Variables {
			vars[k] = gqlValue(v)
		}
		payload["variables"] = vars
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fail(r, metrics.ErrNetwork, err.Error())
	}
	headers := map[string]string{"Content-Type": "application/json", "Accept": "application/json"}
	for k, v := range g.Headers {
		headers[k] = v
	}
	r = t.http.Do(ctx, s, base, spec.Step{
		Protocol: "graphql",
		Name:     step.Name,
		HTTP:     &spec.HTTPStep{Method: "POST", Path: path, Headers: headers, Body: string(body)},
	})
	if r.Err != metrics.ErrNone {
		return r
	}
	// A 200 with an errors array is a GraphQL failure, not a transport one.
	var gr gqlResponse
	if err := json.Unmarshal(r.Body, &gr); err == nil && len(gr.Errors) > 0 {
		r.Err = metrics.ErrStatus
		msg := gr.Errors[0].Message
		if len(gr.Errors) > 1 {
			msg = fmt.Sprintf("%s (and %d more errors)", msg, len(gr.Errors)-1)
		}
		r.ErrMsg = safety.RedactText("graphql: " + msg)
	}
	return r
}

func fail(r proto.Response, kind metrics.ErrKind, msg string) proto.Response {
	r.Err, r.ErrMsg = kind, safety.RedactText(msg)
	if r.Start.IsZero() {
		r.Start = time.Now()
	}
	r.End = time.Now()
	return r
}

// gqlValue turns a rendered variable string into a JSON value: a value that
// parses as JSON (42, true, {"a":1}) is sent as that JSON, anything else as a
// string.
func gqlValue(s string) any {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err == nil {
		return v
	}
	return s
}

// Close drops the session's client.
func (t *Transport) Close(s *proto.Session) { t.http.Close(s) }

// Shutdown closes the shared pool.
func (t *Transport) Shutdown() { t.http.Shutdown() }

// Refused is how many requests were blocked by AllowHost.
func (t *Transport) Refused() int64 { return t.http.Refused() }
