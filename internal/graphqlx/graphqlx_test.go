package graphqlx_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/graphqlx"
	"github.com/lumiocraft/classload/internal/httpx"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/spec"
)

func sess() *proto.Session { return proto.NewSession(1, nil) }

type gqlPayload struct {
	Query         string          `json:"query"`
	OperationName string          `json:"operationName"`
	Variables     json.RawMessage `json:"variables"`
}

func TestGraphQLPostsOperation(t *testing.T) {
	var got gqlPayload
	var gotCT string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method %s, want POST", r.Method)
		}
		gotCT = r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &got); err != nil {
			t.Errorf("bad payload: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":{"user":{"id":"u1","name":"Ada"}}}`)
	}))
	defer srv.Close()
	tr := graphqlx.New(httpx.Options{Timeout: 5 * time.Second})
	defer tr.Shutdown()
	r := tr.Do(context.Background(), sess(), srv.URL, spec.Step{GraphQL: &spec.GraphQLStep{
		Query:         "query GetUser($id: ID!) { user(id: $id) { id name } }",
		Variables:     map[string]string{"id": "u1", "limit": "42", "flag": "true", "who": "ada"},
		OperationName: "GetUser",
	}})
	if r.Err != metrics.ErrNone {
		t.Fatalf("unexpected error: %v %s", r.Err, r.ErrMsg)
	}
	if r.Status != 200 {
		t.Fatalf("status %d", r.Status)
	}
	if gotCT != "application/json" {
		t.Fatalf("content-type %q", gotCT)
	}
	if got.OperationName != "GetUser" || got.Query == "" {
		t.Fatalf("payload missing operation: %+v", got)
	}
	var vars map[string]any
	if err := json.Unmarshal(got.Variables, &vars); err != nil {
		t.Fatalf("variables: %v", err)
	}
	// a value that parses as JSON is sent as that JSON, anything else a string
	if vars["limit"] != float64(42) || vars["flag"] != true || vars["who"] != "ada" || vars["id"] != "u1" {
		t.Fatalf("variables not typed: %+v", vars)
	}
	if string(r.Body) == "" {
		t.Fatal("empty body kept for extracts")
	}
}

func TestGraphQLErrorsMarkStatusFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"errors":[{"message":"field 'usr' does not exist"},{"message":"second"}],"data":null}`)
	}))
	defer srv.Close()
	tr := graphqlx.New(httpx.Options{Timeout: 5 * time.Second})
	defer tr.Shutdown()
	r := tr.Do(context.Background(), sess(), srv.URL, spec.Step{GraphQL: &spec.GraphQLStep{Query: "{ usr }"}})
	if r.Err != metrics.ErrStatus {
		t.Fatalf("err %v, want ErrStatus", r.Err)
	}
	if r.ErrMsg == "" || r.Status != 200 {
		t.Fatalf("msg %q status %d", r.ErrMsg, r.Status)
	}
	if want := "and 1 more"; !contains(r.ErrMsg, want) {
		t.Fatalf("msg %q lacks %q", r.ErrMsg, want)
	}
}

func TestGraphQLRefusesForeignHost(t *testing.T) {
	refused := 0
	tr := graphqlx.New(httpx.Options{
		Timeout:   5 * time.Second,
		AllowHost: func(h string) bool { return h == "allowed.test" },
		OnRefuse:  func() { refused++ },
	})
	defer tr.Shutdown()
	r := tr.Do(context.Background(), sess(), "http://127.0.0.1:1", spec.Step{GraphQL: &spec.GraphQLStep{Query: "{ x }"}})
	if r.Err != metrics.ErrNetwork {
		t.Fatalf("err %v, want ErrNetwork", r.Err)
	}
	if refused != 1 || tr.Refused() != 1 {
		t.Fatalf("refused=%d counter=%d", refused, tr.Refused())
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestGraphQLMultipleErrorsSummarized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"errors":[{"message":"first"},{"message":"second"},{"message":"third"}]}`)
	}))
	defer srv.Close()
	tr := graphqlx.New(httpx.Options{Timeout: 5 * time.Second})
	defer tr.Shutdown()
	r := tr.Do(context.Background(), sess(), srv.URL, spec.Step{GraphQL: &spec.GraphQLStep{Query: "{ x }"}})
	if r.Err != metrics.ErrStatus {
		t.Fatalf("kind %v, want status", r.Err)
	}
	if !strings.Contains(r.ErrMsg, "first") || !strings.Contains(r.ErrMsg, "and 2 more errors") {
		t.Fatalf("the first error and the count of the rest must be in the message: %q", r.ErrMsg)
	}
}

func TestGraphQLDefaultPath(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":{}}`)
	}))
	defer srv.Close()
	tr := graphqlx.New(httpx.Options{Timeout: 5 * time.Second})
	defer tr.Shutdown()
	r := tr.Do(context.Background(), sess(), srv.URL, spec.Step{GraphQL: &spec.GraphQLStep{Query: "{ x }"}})
	if r.Err != metrics.ErrNone || gotPath != "/graphql" {
		t.Fatalf("err %v path %q, want a POST to /graphql", r.Err, gotPath)
	}
}
