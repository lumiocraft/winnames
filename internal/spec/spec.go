// Package spec holds the data model of a test: what to hit, how to load it,
// what counts as pass or fail. Every other package consumes these types.
// The scenario package fills them from YAML or JSON, the importers fill them
// from HAR, curl, OpenAPI and Postman, and the engine executes them.
package spec

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration is a time.Duration that reads and writes "30s", "5m", "1h30m" in
// YAML and JSON, and also accepts a bare number as seconds.
type Duration time.Duration

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

func parseDuration(s string) (Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return Duration(f * float64(time.Second)), nil
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q (use 30s, 5m, 1h30m)", s)
	}
	return Duration(v), nil
}

func (d Duration) String() string { return time.Duration(d).String() }

// MarshalJSON writes "30s".
func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(d.String()) }

// UnmarshalJSON reads "30s" or a number of seconds.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		var f float64
		if err2 := json.Unmarshal(b, &f); err2 != nil {
			return fmt.Errorf("duration must be a string like 30s or a number of seconds")
		}
		*d = Duration(f * float64(time.Second))
		return nil
	}
	v, err := parseDuration(s)
	*d = v
	return err
}

// MarshalYAML writes "30s".
func (d Duration) MarshalYAML() (any, error) { return d.String(), nil }

// UnmarshalYAML reads "30s" or a number of seconds.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := parseDuration(n.Value)
	*d = v
	return err
}

// Test is one complete, runnable load test.
type Test struct {
	BaseDir    string            `json:"-" yaml:"-"` // directory of the test file; feeder paths are relative to it
	Name       string            `json:"name" yaml:"name"`
	Target     Target            `json:"target" yaml:"target"`
	Safety     Safety            `json:"safety" yaml:"safety"`
	Vars       map[string]string `json:"vars,omitempty" yaml:"vars,omitempty"`
	Feeders    []Feeder          `json:"feeders,omitempty" yaml:"feeders,omitempty"`
	Scenarios  []Scenario        `json:"scenarios" yaml:"scenarios"`
	Thresholds []Threshold       `json:"thresholds,omitempty" yaml:"thresholds,omitempty"`
	Setup      []Step            `json:"setup,omitempty" yaml:"setup,omitempty"`       // runs once before the workload; its extracts become shared Vars
	Teardown   []Step            `json:"teardown,omitempty" yaml:"teardown,omitempty"` // runs once after the workload
	Metrics    []MetricDef       `json:"metrics,omitempty" yaml:"metrics,omitempty"`   // custom metrics fed by Step.Record
	Auth       *Auth             `json:"auth,omitempty" yaml:"auth,omitempty"`
	Warmup     Duration          `json:"warmup,omitempty" yaml:"warmup,omitempty"` // samples in this window are discarded
}

// Target names the system under test. BaseURL is joined with each request path.
type Target struct {
	BaseURL            string            `json:"base_url" yaml:"base_url"`
	HTTP2              bool              `json:"http2,omitempty" yaml:"http2,omitempty"`
	KeepAlive          *bool             `json:"keep_alive,omitempty" yaml:"keep_alive,omitempty"` // nil means true
	InsecureSkipVerify bool              `json:"insecure_skip_verify,omitempty" yaml:"insecure_skip_verify,omitempty"`
	RequestTimeout     Duration          `json:"request_timeout,omitempty" yaml:"request_timeout,omitempty"`
	MaxConnsPerHost    int               `json:"max_conns_per_host,omitempty" yaml:"max_conns_per_host,omitempty"`
	MaxDials           int               `json:"max_dials,omitempty" yaml:"max_dials,omitempty"`               // concurrent connection attempts; default 32
	FollowRedirects    *bool             `json:"follow_redirects,omitempty" yaml:"follow_redirects,omitempty"` // nil means true
	MaxRedirects       int               `json:"max_redirects,omitempty" yaml:"max_redirects,omitempty"`
	Retries            int               `json:"retries,omitempty" yaml:"retries,omitempty"`
	AcceptEncoding     string            `json:"accept_encoding,omitempty" yaml:"accept_encoding,omitempty"`
	DiscardBody        bool              `json:"discard_body,omitempty" yaml:"discard_body,omitempty"`
	Resolve            map[string]string `json:"resolve,omitempty" yaml:"resolve,omitempty"`     // host -> ip override
	IPFamily           string            `json:"ip_family,omitempty" yaml:"ip_family,omitempty"` // 4 | 6 | any
	TLS                *TLS              `json:"tls,omitempty" yaml:"tls,omitempty"`
}

// Safety is the ownership statement and limits stored inside the test file.
// The command line must repeat the host (--yes) for any non-local target.
type Safety struct {
	IOwnThis  bool     `json:"i_own_this" yaml:"i_own_this"`
	Host      string   `json:"host" yaml:"host"`                               // must equal the target host:port
	Allowlist []string `json:"allowlist,omitempty" yaml:"allowlist,omitempty"` // extra hosts requests may reach
}

// Scenario is a weighted user journey with its own workload.
type Scenario struct {
	Name         string            `json:"name" yaml:"name"`
	Workload     Workload          `json:"workload" yaml:"workload"`
	Think        Think             `json:"think,omitempty" yaml:"think,omitempty"`                 // pause between steps
	Weight       float64           `json:"weight,omitempty" yaml:"weight,omitempty"`               // share of VUs or rate when scenarios split one workload
	Env          map[string]string `json:"env,omitempty" yaml:"env,omitempty"`                     // per-scenario vars
	GracefulStop Duration          `json:"graceful_stop,omitempty" yaml:"graceful_stop,omitempty"` // time to let iterations finish after the end
	Pacing       Duration          `json:"pacing,omitempty" yaml:"pacing,omitempty"`               // fixed iteration length: sleep the remainder
	Steps        []Step            `json:"steps" yaml:"steps"`
}

// Workload models: "closed" runs a fixed or staged number of virtual users in
// a loop; "open" starts iterations at a fixed or staged arrival rate whatever
// the response time, which is the model that avoids coordinated omission.
type Workload struct {
	Model       string   `json:"model" yaml:"model"` // closed | open
	VUs         int      `json:"vus,omitempty" yaml:"vus,omitempty"`
	Duration    Duration `json:"duration,omitempty" yaml:"duration,omitempty"`
	Rate        float64  `json:"rate,omitempty" yaml:"rate,omitempty"`           // open: iterations per TimeUnit
	TimeUnit    Duration `json:"time_unit,omitempty" yaml:"time_unit,omitempty"` // default 1s
	PreallocVUs int      `json:"prealloc_vus,omitempty" yaml:"prealloc_vus,omitempty"`
	// VUPool is the most VUs an open workload may use to keep up with its
	// arrival rate. It is a sizing hint, bounded by the --max-vus cap; the cap
	// itself can never be set from the test file.
	VUPool  int     `json:"vu_pool,omitempty" yaml:"vu_pool,omitempty"`
	Stages  []Stage `json:"stages,omitempty" yaml:"stages,omitempty"`
	Profile string  `json:"profile,omitempty" yaml:"profile,omitempty"` // spike | soak | stress | breakpoint (expands to Stages)
	// Iterations > 0 ends the workload after that many iterations in total
	// (shared by all VUs), or per VU when PerVU is true. Duration may then be zero.
	Iterations int      `json:"iterations,omitempty" yaml:"iterations,omitempty"`
	PerVU      bool     `json:"per_vu,omitempty" yaml:"per_vu,omitempty"`
	StartAfter Duration `json:"start_after,omitempty" yaml:"start_after,omitempty"` // offset from run start
	// ArrivalPhase (0 to 1, open workloads) shifts the arrival count by a fraction
	// of one arrival. A cluster gives worker i of n the phase i/n so that the
	// workers' whole-number arrival counts add up to the plan's total (3 workers
	// at 100 arrivals in all would otherwise each round 33.3 down to 33).
	ArrivalPhase float64 `json:"arrival_phase,omitempty" yaml:"arrival_phase,omitempty"`
}

// Stage moves the load linearly to Target over Duration. Target is VUs for a
// closed workload and iterations per TimeUnit for an open one.
type Stage struct {
	Duration Duration `json:"duration" yaml:"duration"`
	Target   float64  `json:"target" yaml:"target"`
}

// Think is a pause. Kind: none | fixed | uniform | normal | exponential.
type Think struct {
	Kind   string   `json:"kind,omitempty" yaml:"kind,omitempty"`
	Min    Duration `json:"min,omitempty" yaml:"min,omitempty"`
	Max    Duration `json:"max,omitempty" yaml:"max,omitempty"`
	Mean   Duration `json:"mean,omitempty" yaml:"mean,omitempty"`
	Stddev Duration `json:"stddev,omitempty" yaml:"stddev,omitempty"`
}

// Step is one action in a journey. Protocol selects the transport that runs it.
type Step struct {
	Name     string       `json:"name" yaml:"name"`
	Protocol string       `json:"protocol,omitempty" yaml:"protocol,omitempty"` // http (default) | ws | graphql | grpc
	HTTP     *HTTPStep    `json:"http,omitempty" yaml:"http,omitempty"`
	WS       *WSStep      `json:"ws,omitempty" yaml:"ws,omitempty"`
	GraphQL  *GraphQLStep `json:"graphql,omitempty" yaml:"graphql,omitempty"`
	GRPC     *GRPCStep    `json:"grpc,omitempty" yaml:"grpc,omitempty"`
	Extract  []Extract    `json:"extract,omitempty" yaml:"extract,omitempty"`
	Checks   []Check      `json:"checks,omitempty" yaml:"checks,omitempty"`
	Think    *Think       `json:"think,omitempty" yaml:"think,omitempty"`     // overrides the scenario think time after this step
	Group    string       `json:"group,omitempty" yaml:"group,omitempty"`     // reporting group; step metrics roll up under it
	Record   []Record     `json:"record,omitempty" yaml:"record,omitempty"`   // feeds custom metrics from this response
	Include  string       `json:"include,omitempty" yaml:"include,omitempty"` // path of a shared step list to insert here
}

// HTTPStep is one HTTP request. Strings may contain {{var}} and {{feeder_name.field}} (for example {{users.email}}).
type HTTPStep struct {
	Method    string            `json:"method,omitempty" yaml:"method,omitempty"`
	Path      string            `json:"path" yaml:"path"`
	Headers   map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"`
	Body      string            `json:"body,omitempty" yaml:"body,omitempty"`
	Form      map[string]string `json:"form,omitempty" yaml:"form,omitempty"`           // application/x-www-form-urlencoded
	Multipart []Part            `json:"multipart,omitempty" yaml:"multipart,omitempty"` // multipart/form-data
	BodyFile  string            `json:"body_file,omitempty" yaml:"body_file,omitempty"` // path relative to the test file
}

// WSStep opens (once per VU), sends to, or reads from a WebSocket.
type WSStep struct {
	Action  string   `json:"action" yaml:"action"` // connect | send | expect | close
	Path    string   `json:"path,omitempty" yaml:"path,omitempty"`
	Message string   `json:"message,omitempty" yaml:"message,omitempty"`
	Timeout Duration `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	Binary  bool     `json:"binary,omitempty" yaml:"binary,omitempty"` // send: Message is base64 and goes out as a binary frame
}

// GraphQLStep runs one GraphQL operation over HTTP POST. Strings may contain
// {{var}} templates. A variable value that parses as JSON (a number, true, an
// object) is sent as that JSON value, anything else as a string.
type GraphQLStep struct {
	Path          string            `json:"path,omitempty" yaml:"path,omitempty"` // default /graphql
	Query         string            `json:"query" yaml:"query"`
	Variables     map[string]string `json:"variables,omitempty" yaml:"variables,omitempty"`
	OperationName string            `json:"operation_name,omitempty" yaml:"operation_name,omitempty"`
	Headers       map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"`
}

// GRPCStep calls one gRPC method. Message and Messages are JSON documents
// mapped onto the method's request type (found through server reflection).
// Strings may contain {{var}} templates.
type GRPCStep struct {
	RPC      string            `json:"rpc" yaml:"rpc"` // fully qualified: package.Service/Method
	Message  string            `json:"message,omitempty" yaml:"message,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	// Stream: empty for a unary call, or server (one message out, many back),
	// client (messages out, one back), bidi (messages out, many back).
	Stream   string   `json:"stream,omitempty" yaml:"stream,omitempty"`
	Messages []string `json:"messages,omitempty" yaml:"messages,omitempty"` // client and bidi streams
	MaxRecv  int      `json:"max_recv,omitempty" yaml:"max_recv,omitempty"` // server and bidi: stop after this many replies (0 means 100)
}

// Extract copies a value out of a response into a VU variable.
// From: body_json | body_regex | header | status.
type Extract struct {
	Var      string `json:"var" yaml:"var"`
	From     string `json:"from" yaml:"from"`
	Expr     string `json:"expr" yaml:"expr"`                             // json path (a.b.0.c), regex with one group, or header name
	Default  string `json:"default,omitempty" yaml:"default,omitempty"`   // value when nothing matches
	Required bool   `json:"required,omitempty" yaml:"required,omitempty"` // a miss fails the step
}

// Check marks a response as passed or failed. Kind: status | status_in |
// body_contains | body_not_contains | json_eq | latency_lt | header_eq.
type Check struct {
	Kind  string `json:"kind" yaml:"kind"`
	Expr  string `json:"expr,omitempty" yaml:"expr,omitempty"`
	Value string `json:"value,omitempty" yaml:"value,omitempty"`
}

// Feeder supplies per-iteration data rows from a CSV or JSON file.
type Feeder struct {
	Name     string `json:"name" yaml:"name"`
	File     string `json:"file" yaml:"file"`
	Format   string `json:"format,omitempty" yaml:"format,omitempty"`     // csv | json
	Strategy string `json:"strategy,omitempty" yaml:"strategy,omitempty"` // queue | circular | random
}

// Threshold is a pass/fail rule over a metric, for example
// {Metric: "http_req_duration", Agg: "p95", Op: "<", Value: 300} (milliseconds).
type Threshold struct {
	Metric   string  `json:"metric" yaml:"metric"` // http_req_duration | http_req_failed | iterations | http_reqs | checks
	Scenario string  `json:"scenario,omitempty" yaml:"scenario,omitempty"`
	Step     string  `json:"step,omitempty" yaml:"step,omitempty"`
	Agg      string  `json:"agg" yaml:"agg"` // p50 p90 p95 p99 p999 avg min max rate count
	Op       string  `json:"op" yaml:"op"`   // < <= > >= == != (exact compare: for counts, not latencies)
	Value    float64 `json:"value" yaml:"value"`
	AbortOn  bool    `json:"abort_on_fail,omitempty" yaml:"abort_on_fail,omitempty"`
}

// MetricDef declares a custom metric.
type MetricDef struct {
	Name string `json:"name" yaml:"name"`
	Kind string `json:"kind" yaml:"kind"` // counter | gauge | rate | trend
}

// Record feeds a custom metric from a response: a value extracted by Expr
// (json path, header name, or "duration" / "size" / "status").
type Record struct {
	Metric string `json:"metric" yaml:"metric"`
	From   string `json:"from" yaml:"from"`
	Expr   string `json:"expr,omitempty" yaml:"expr,omitempty"`
}

// Auth is a helper that adds credentials to every request.
type Auth struct {
	Kind     string `json:"kind" yaml:"kind"` // bearer | basic | api_key | oauth2_client_credentials
	Token    string `json:"token,omitempty" yaml:"token,omitempty"`
	User     string `json:"user,omitempty" yaml:"user,omitempty"`
	Password string `json:"password,omitempty" yaml:"password,omitempty"`
	Header   string `json:"header,omitempty" yaml:"header,omitempty"` // api_key header name
	TokenURL string `json:"token_url,omitempty" yaml:"token_url,omitempty"`
	ClientID string `json:"client_id,omitempty" yaml:"client_id,omitempty"`
	Secret   string `json:"client_secret,omitempty" yaml:"client_secret,omitempty"`
	Scope    string `json:"scope,omitempty" yaml:"scope,omitempty"`
}

// TLS holds client-side TLS settings.
type TLS struct {
	MinVersion string `json:"min_version,omitempty" yaml:"min_version,omitempty"` // 1.2 | 1.3
	CAFile     string `json:"ca_file,omitempty" yaml:"ca_file,omitempty"`
	CertFile   string `json:"cert_file,omitempty" yaml:"cert_file,omitempty"`
	KeyFile    string `json:"key_file,omitempty" yaml:"key_file,omitempty"`
	ServerName string `json:"server_name,omitempty" yaml:"server_name,omitempty"`
}

// Part is one multipart/form-data field or file.
type Part struct {
	Name        string `json:"name" yaml:"name"`
	Value       string `json:"value,omitempty" yaml:"value,omitempty"`
	File        string `json:"file,omitempty" yaml:"file,omitempty"`
	ContentType string `json:"content_type,omitempty" yaml:"content_type,omitempty"`
}
