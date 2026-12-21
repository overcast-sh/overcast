package athena

// restJson1 adapter. Current AWS SDKs and the AWS CLI address Athena by the
// model's @http bindings (GET /engine-versions, POST /workgroups, ...) instead
// of X-Amz-Target. Every route here is one of the typed operations Dispatch
// already serves, found by name in the generated manifest, so the awsJson1.1
// and restJson1 wires share one implementation. The adapter's only job is to
// fold the binding's labels and query members into the JSON document the typed
// input decodes from; typed_*.go decides everything else.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"

	"github.com/overcast-sh/overcast/internal/awsapi"
	"github.com/overcast-sh/overcast/internal/awsshapes"
	"github.com/overcast-sh/overcast/internal/protocol"
	"github.com/overcast-sh/overcast/internal/protocol/codec"
)

// Roots are the first path segments of the Athena bindings Overcast serves,
// other than /tags, whose ARN-dispatched router is TagsRouter. Each is also a
// legal S3 bucket name, so the main router mounts them behind a
// signing-name dispatcher.
var Roots = []string{
	"/workgroups",
	"/data-catalogs",
	"/named-queries",
	"/query-executions",
	"/engine-versions",
	"/batch-get-named-queries",
	"/batch-get-query-executions",
}

const tagsRoot = "/tags"

// Query members whose type is not a string. Every other query member the
// served operations bind is a string. restbinding_test.go checks both sets
// against the model.
var (
	intQueryMembers  = map[string]bool{"MaxResults": true}
	boolQueryMembers = map[string]bool{"RecursiveDeleteOption": true, "DeleteCatalogOnly": true}
	listQueryMembers = map[string]bool{"TagKeys": true, "AttributesToGet": true}
)

// restBinding is one operation's modeled method and URI.
type restBinding struct {
	name, method, uri string
}

// restBindings returns the model's restJson1 binding of every typed operation,
// sorted by name.
func (s *Service) restBindings() []restBinding {
	names := make([]string, 0, len(s.typedOp))
	for name := range s.typedOp {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []restBinding
	for _, name := range names {
		for _, m := range awsapi.Operations(serviceName, name) {
			if m.Protocol == awsapi.ProtocolRESTJSON && m.HTTPMethod != "" {
				out = append(out, restBinding{name: name, method: m.HTTPMethod, uri: m.URI})
			}
		}
	}
	return out
}

// RootRouters returns one sub-router per entry of Roots, with patterns
// relative to the root, for the main router to mount behind its dispatcher.
func (s *Service) RootRouters() map[string]chi.Router {
	routers := make(map[string]chi.Router, len(Roots))
	for _, root := range Roots {
		routers[root] = chi.NewRouter()
	}
	for _, b := range s.restBindings() {
		root, rel := splitRoot(b.uri)
		if root == tagsRoot {
			continue
		}
		if r, ok := routers[root]; ok {
			r.MethodFunc(b.method, rel, s.restHandler(b))
		}
	}
	return routers
}

// TagsRouter returns the router for the tag operations under /tags/{ResourceARN},
// a path space the main router shares between services and dispatches by the
// ARN's service.
func (s *Service) TagsRouter() chi.Router {
	r := chi.NewRouter()
	for _, b := range s.restBindings() {
		if root, _ := splitRoot(b.uri); root == tagsRoot {
			r.MethodFunc(b.method, "/*", s.restHandler(b))
		}
	}
	return r
}

// splitRoot splits "/workgroups/{WorkGroup}" into "/workgroups" and
// "/{WorkGroup}", and "/engine-versions" into "/engine-versions" and "/".
func splitRoot(uri string) (root, rel string) {
	trimmed := strings.TrimPrefix(uri, "/")
	first, rest, found := strings.Cut(trimmed, "/")
	if !found {
		return "/" + first, "/"
	}
	return "/" + first, "/" + rest
}

// uriLabels lists the {Label} members of a URI template, in order.
func uriLabels(uri string) []string {
	var labels []string
	for _, seg := range strings.Split(uri, "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			labels = append(labels, strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(seg, "{"), "}"), "+"))
		}
	}
	return labels
}

// queryMembers returns the query-bound members of an operation's input, keyed
// by query parameter name, from the model's shape table. The table is decoded
// on first use rather than at construction.
func queryMembers(operation string) (map[string]string, error) {
	svc, ok, err := awsshapes.Lookup("athena")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("athena has no shape table")
	}
	op, ok := svc.Operation(operation)
	if !ok || op.Input == nil {
		return nil, fmt.Errorf("athena operation %s is not in the shape table", operation)
	}
	out := map[string]string{}
	for _, m := range op.Input.Members {
		if m.Query != "" {
			out[m.Query] = m.Name
		}
	}
	return out, nil
}

func (s *Service) restHandler(b restBinding) http.HandlerFunc {
	typed := s.typedOp[b.name]
	labels := uriLabels(b.uri)
	var (
		once    sync.Once
		queries map[string]string
		qerr    error
	)
	return func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { queries, qerr = queryMembers(b.name) })
		if qerr != nil {
			codec.RESTJSON.WriteError(w, r, errInternal(qerr))
			return
		}
		doc, aerr := restDocument(r, labels, queries)
		if aerr != nil {
			codec.RESTJSON.WriteError(w, r, aerr)
			return
		}
		merged, _ := json.Marshal(doc)
		r.Body = io.NopCloser(bytes.NewReader(merged))
		typed.Invoke(w, r, codec.RESTJSON)
	}
}

// restDocument builds the JSON document an operation's input decodes from: the
// request body, then the URI labels, then the query members. A label or query
// member wins over a body member of the same name, as it does in Smithy, where
// a bound member is never in the body. Only the query parameters the binding
// declares (queries, parameter name to member name) are folded in; any other
// parameter is ignored.
func restDocument(r *http.Request, labels []string, queries map[string]string) (map[string]any, *protocol.AWSError) {
	doc := map[string]any{}
	if r.Body != nil {
		raw, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			return nil, protocol.ErrSerialization("The request body could not be read: " + err.Error())
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, &doc); err != nil {
				return nil, protocol.ErrSerialization("The request body could not be parsed as JSON: " + err.Error())
			}
		}
	}
	for _, name := range labels {
		raw := chi.URLParam(r, name)
		if name == "ResourceARN" {
			raw = strings.TrimPrefix(chi.URLParam(r, "*"), "/")
		}
		if value, err := url.PathUnescape(raw); err == nil {
			raw = value
		}
		doc[name] = raw
	}
	for name, values := range r.URL.Query() {
		member, declared := queries[name]
		if !declared || len(values) == 0 {
			continue
		}
		value, aerr := restQueryValue(member, values)
		if aerr != nil {
			return nil, aerr
		}
		doc[member] = value
	}
	return doc, nil
}

func restQueryValue(name string, values []string) (any, *protocol.AWSError) {
	switch {
	case listQueryMembers[name]:
		return values, nil
	case intQueryMembers[name]:
		n, err := strconv.Atoi(values[0])
		if err != nil {
			return nil, errInvalidRequest("%s must be an integer.", name)
		}
		return n, nil
	case boolQueryMembers[name]:
		v, err := strconv.ParseBool(values[0])
		if err != nil {
			return nil, errInvalidRequest("%s must be a boolean.", name)
		}
		return v, nil
	}
	return values[0], nil
}
