// Package sdkcall runs one AWS API action, named the way an AWS SDK
// integration names it, against Overcast's own router.
//
// It is the machinery behind Step Functions' `arn:aws:states:::aws-sdk:<service>:<action>`
// resources and EventBridge Scheduler's universal targets
// (`arn:aws:scheduler:::aws-sdk:<service>:<action>`). Every modeled action of
// every service Overcast implements is reachable, over whichever protocol the
// service speaks. The operation's Smithy shapes (internal/awsshapes) drive a
// real wire request — an X-Amz-Target JSON body, a Query form, a REST call with
// its labels, query string, headers and payload, or a Smithy RPC v2 CBOR body —
// which goes through the router exactly as an SDK call would (request.go). The
// response is read back through the output shape (response.go).
//
// The conventions are AWS's own for SDK integrations, which run on the AWS SDK
// for Java v2:
//
//   - parameter and result member names are PascalCase whatever the service's
//     wire casing, while map keys — user data such as tags, S3 metadata or
//     DynamoDB attribute names — are left exactly as written;
//   - timestamps come back as ISO-8601 strings, blobs as base64 strings, and a
//     payload blob (an S3 object's Body, a Lambda Payload) as its text;
//   - errors are named `<Service>.<Exception>`, the SDK's exception class for
//     the modeled error (S3.NoSuchKeyException, Iam.NoSuchEntityException), or
//     `<Service>.<Service>Exception` for an error the model does not declare
//     (Ec2.Ec2Exception).
package sdkcall

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/overcast-sh/overcast/internal/awsapi"
	"github.com/overcast-sh/overcast/internal/awsshapes"
)

// ResolveKind says why an action could not be resolved.
type ResolveKind int

const (
	// NotAnAction means AWS has no such service or action: a definition error.
	NotAnAction ResolveKind = iota
	// Unsupported means AWS models the action but Overcast cannot run it: the
	// service is not emulated, its shapes are missing, it streams events, or it
	// speaks no protocol Overcast can call.
	Unsupported
	// Internal means Overcast's own shape table could not be read.
	Internal
)

// ResolveError is returned by Resolve.
type ResolveError struct {
	Kind    ResolveKind
	Message string
}

func (e *ResolveError) Error() string { return e.Message }

// Call is one resolved aws-sdk action.
type Call struct {
	service  string // as written ("s3", "cloudwatchlogs")
	action   string // as written ("getObject")
	op       awsapi.Operation
	svc      *awsshapes.Service
	shape    *awsshapes.Shape // the operation
	protocol awsapi.Protocol
	prefix   string // error-name prefix ("S3", "DynamoDb")
}

// Operation returns the modeled operation the call resolved to.
func (c *Call) Operation() awsapi.Operation { return c.op }

// Input returns the operation's input shape, nil when it takes none.
func (c *Call) Input() *awsshapes.Shape { return c.shape.Input }

// Prefix is the SDK client name that starts every error name ("S3", "Ec2").
func (c *Call) Prefix() string { return c.prefix }

// operations caches the manifest lookup for each service/action pair, so the
// corpus is scanned once per pair.
var operations sync.Map

// Find resolves an aws-sdk service name and camelCase action to its modeled
// operation. The service name is the SDK's own identifier with spaces and
// hyphens removed and lower-cased — `sfn`, `dynamodb`, `secretsmanager`,
// `cloudwatchlogs` — which is how AWS spells it in the Resource ARN; the action
// is the operation name with a lower-case first letter, and AWS rejects any
// other spelling.
func Find(service, action string) (awsapi.Operation, bool) {
	if r, _ := utf8.DecodeRuneInString(action); !unicode.IsLower(r) {
		return awsapi.Operation{}, false
	}
	key := service + ":" + action
	if cached, ok := operations.Load(key); ok {
		op, found := cached.(awsapi.Operation)
		return op, found
	}
	name := Capitalize(action)
	var match awsapi.Operation
	found := false
	awsapi.WalkOperations(func(op awsapi.Operation) bool {
		if op.Name == name && normalizeSDKID(op.SDKID) == service {
			match, found = op, true
			return false
		}
		return true
	})
	if found {
		operations.Store(key, match)
	} else {
		operations.Store(key, false)
	}
	return match, found
}

func normalizeSDKID(id string) string {
	return strings.ToLower(strings.NewReplacer(" ", "", "-", "").Replace(id))
}

// protocolPreference is the order AWS SDKs choose among the protocols a service
// declares — the Smithy protocol-selection order, most efficient first.
// CloudWatch, which declares CBOR, JSON and Query, is called over CBOR.
var protocolPreference = []awsapi.Protocol{
	awsapi.ProtocolRPCV2CBOR,
	awsapi.ProtocolAWSJSON10,
	awsapi.ProtocolAWSJSON11,
	awsapi.ProtocolRESTJSON,
	awsapi.ProtocolRESTXML,
	awsapi.ProtocolAWSQuery,
	awsapi.ProtocolEC2Query,
}

// Resolve finds the operation and its shapes. A service/action AWS does not
// model is a NotAnAction error; a modeled one Overcast has no shape table for
// is an Unsupported gap and fails loudly.
func Resolve(service, action string) (*Call, *ResolveError) {
	op, found := Find(service, action)
	if !found {
		return nil, &ResolveError{NotAnAction, "aws-sdk:" + service + ":" + action + " does not name an AWS API action"}
	}
	svc, ok, err := awsshapes.Lookup(op.Service)
	if err != nil {
		return nil, &ResolveError{Internal, "the " + op.SDKID + " shape table could not be read: " + err.Error()}
	}
	if !ok {
		return nil, &ResolveError{Unsupported, "the aws-sdk:" + service + ":" + action + " integration — " + op.SDKID + " is not a service Overcast implements"}
	}
	shape, ok := svc.Operation(op.Name)
	if !ok {
		return nil, &ResolveError{Unsupported, "the aws-sdk:" + service + ":" + action + " integration — its shapes are missing from Overcast's " + op.SDKID + " table"}
	}
	if shape.HasEventStream() {
		return nil, &ResolveError{Unsupported, "the aws-sdk:" + service + ":" + action + " integration — it streams events, which AWS does not offer as an SDK integration"}
	}
	call := &Call{service: service, action: action, op: op, svc: svc, shape: shape, prefix: errorPrefix(op.SDKID)}
	for _, p := range protocolPreference {
		if svc.Supports(p) {
			call.protocol = p
			break
		}
	}
	if call.protocol == awsapi.ProtocolUnknown {
		return nil, &ResolveError{Unsupported, "the aws-sdk:" + service + ":" + action + " integration — " + op.SDKID + " speaks no protocol Overcast can call"}
	}
	return call, nil
}

// CallError is a service's refusal, named the way the SDK integration reports
// it: Name is `<Service>.<Exception>`, Cause the message with its SDK suffix.
type CallError struct {
	Name  string
	Cause string
}

func (e *CallError) Error() string { return e.Name + ": " + e.Cause }

// Invoke builds the wire request from params, runs it against router in region
// and returns the decoded result. A non-2xx answer is a *CallError; a request
// that cannot be built or a response that cannot be read is a plain error.
func (c *Call) Invoke(ctx context.Context, router http.Handler, region string, params map[string]any) (any, error) {
	// A caller's context may carry the routing state of a request still in
	// flight; chi would reuse it for this one. Start the request's own.
	ctx = context.WithValue(ctx, chi.RouteCtxKey, chi.NewRouteContext())
	req, err := c.BuildRequest(ctx, params)
	if err != nil {
		return nil, &BuildError{Err: err}
	}
	req.Header.Set("X-Overcast-Region", region)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code >= 300 {
		return nil, c.wireError(rec)
	}
	result, err := c.DecodeResponse(rec)
	if err != nil {
		return nil, &DecodeError{Err: err, Service: c.op.SDKID, Operation: c.op.Name}
	}
	return result, nil
}

// BuildError wraps a failure to render the parameters as a request.
type BuildError struct{ Err error }

func (e *BuildError) Error() string { return e.Err.Error() }
func (e *BuildError) Unwrap() error { return e.Err }

// DecodeError wraps a failure to read a successful response.
type DecodeError struct {
	Err                error
	Service, Operation string
}

func (e *DecodeError) Error() string {
	return "the " + e.Service + " " + e.Operation + " response could not be decoded: " + e.Err.Error()
}
func (e *DecodeError) Unwrap() error { return e.Err }

// wireError turns a failed response into the error AWS raises: the SDK
// exception for the modeled error, else the service's base exception.
func (c *Call) wireError(rec *httptest.ResponseRecorder) *CallError {
	code, message, requestID := c.ErrorDetails(rec)
	exception := c.prefix + "Exception"
	if shape, ok := c.svc.ErrorShape(code); ok {
		exception = exceptionName(shape.Name)
	}
	cause := message
	if cause == "" {
		cause = http.StatusText(rec.Code)
	}
	cause += " (Service: " + c.prefix + ", Status Code: " + strconv.Itoa(rec.Code) + ", Request ID: " + requestID
	if code != "" {
		cause += ", Error Code: " + code
	}
	cause += ")"
	return &CallError{Name: c.prefix + "." + exception, Cause: cause}
}

// errorPrefix is the AWS SDK for Java v2 client name for a service — the first
// half of every SDK integration error name.
func errorPrefix(sdkID string) string { return javaPascalCase(sdkID) }

// exceptionName is the Java v2 exception class for a modeled error shape: a
// "Fault" suffix becomes "Exception", any other name gains it.
func exceptionName(shape string) string {
	base := strings.TrimSuffix(shape, "Fault")
	if !strings.HasSuffix(base, "Exception") {
		base += "Exception"
	}
	return javaPascalCase(base)
}

// versionSuffix splits a trailing lower-case version marker off an acronym
// ("SESv2" → "SES V2"), which the Java code generator treats as its own word.
var versionSuffix = regexp.MustCompile(`([A-Z])v(\d+)$`)

// javaPascalCase reproduces the Java v2 code generator's class naming: split
// into words at spaces, hyphens and case boundaries, then capitalise each word
// and lower-case the rest of it — "DynamoDB" → "DynamoDb", "EC2" → "Ec2",
// "CloudWatch Logs" → "CloudWatchLogs", "DBInstanceNotFound" →
// "DbInstanceNotFound".
func javaPascalCase(s string) string {
	var out strings.Builder
	for _, word := range strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == '-' || r == '_' }) {
		word = versionSuffix.ReplaceAllString(word, "$1 V$2")
		for _, part := range strings.Fields(word) {
			for _, token := range splitWordBoundaries(part) {
				out.WriteString(strings.ToUpper(token[:1]) + strings.ToLower(token[1:]))
			}
		}
	}
	return out.String()
}

// splitWordBoundaries splits "DBInstanceNotFound" into DB, Instance, Not,
// Found: a new word starts at a lower→upper transition, and before the last
// capital of an acronym that runs into a lower-case word. Digits stay with
// the word they follow.
func splitWordBoundaries(s string) []string {
	runes := []rune(s)
	var words []string
	start := 0
	for i := 1; i < len(runes); i++ {
		prev, cur := runes[i-1], runes[i]
		boundary := unicode.IsLower(prev) && unicode.IsUpper(cur)
		if !boundary && unicode.IsUpper(prev) && unicode.IsUpper(cur) && i+1 < len(runes) && unicode.IsLower(runes[i+1]) {
			boundary = true
		}
		if unicode.IsDigit(prev) && unicode.IsUpper(cur) {
			boundary = true
		}
		if boundary {
			words = append(words, string(runes[start:i]))
			start = i
		}
	}
	return append(words, string(runes[start:]))
}

// Member finds the input member a PascalCase parameter names. The API's
// spelling (DBInstanceIdentifier) matches exactly; the SDKs' spelling, which
// writes an acronym as a word (DbInstanceIdentifier), matches when no member
// has that exact name, so a caller written for either works. Matching ignores
// case rather than re-deriving each SDK's acronym rules.
func Member(structure *awsshapes.Shape, param string) *awsshapes.Member {
	if structure == nil {
		return nil
	}
	var loose *awsshapes.Member
	for _, m := range structure.Members {
		name := Capitalize(m.Name)
		if name == param {
			return m
		}
		if loose == nil && strings.EqualFold(name, param) {
			loose = m
		}
	}
	return loose
}

// Capitalize upper-cases the first rune of s.
func Capitalize(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}
