package athena

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/overcast-sh/overcast/internal/awsshapes"
	"github.com/overcast-sh/overcast/internal/awsshapes/awsshapestest"
)

// TestRESTBindings_matchTheModel checks the adapter's assumptions about every
// served operation against the model's member bindings: each route has a root
// the router mounts, its labels are the URI's, query members are named like the
// members they bind, and no member is bound to a header or the payload.
func TestRESTBindings_matchTheModel(t *testing.T) {
	// Given: the committed shape table for Athena
	awsshapestest.UseCommittedTables()
	svc, ok, err := awsshapes.Lookup("athena")
	if err != nil || !ok {
		t.Fatalf("Lookup(athena) = %v, %v", ok, err)
	}
	s, _ := newTestService(t)

	bindings := s.restBindings()
	if len(bindings) != len(s.typedOp) {
		t.Errorf("%d operations have a restJson1 binding, want all %d typed operations", len(bindings), len(s.typedOp))
	}
	for _, b := range bindings {
		t.Run(b.name, func(t *testing.T) {
			// When: the binding is compared with the model's operation shape
			shape, ok := svc.Operation(b.name)
			if !ok {
				t.Fatalf("model has no operation %s", b.name)
			}
			if shape.Method != b.method || shape.URI != b.uri {
				t.Errorf("manifest binds %s %s, model shape %s %s", b.method, b.uri, shape.Method, shape.URI)
			}

			// Then: the root is mounted
			if root, _ := splitRoot(b.uri); root != tagsRoot && !slices.Contains(Roots, root) {
				t.Errorf("root %s of %s is not mounted", root, b.uri)
			}

			// And: every bound member is one the adapter folds in correctly
			var labels []string
			for _, m := range shape.Input.Members {
				switch {
				case m.Label:
					labels = append(labels, m.Name)
				case m.Query != "":
					if m.Query != m.Name {
						t.Errorf("query member %s is bound as %q", m.Name, m.Query)
					}
					checkQueryKind(t, m)
				case m.Header != "" || m.PrefixHeader != nil || m.Payload || m.QueryParams:
					t.Errorf("member %s has a binding the adapter does not read", m.Name)
				}
			}
			got := uriLabels(b.uri)
			slices.Sort(got)
			slices.Sort(labels)
			if !slices.Equal(got, labels) {
				t.Errorf("URI labels %v, model labels %v", got, labels)
			}
			for _, m := range shape.Output.Members {
				if m.Header != "" || m.PrefixHeader != nil || m.Payload || m.ResponseCode {
					t.Errorf("output member %s is bound outside the body", m.Name)
				}
			}
		})
	}
}

func checkQueryKind(t *testing.T, m *awsshapes.Member) {
	t.Helper()
	kind := m.Target.Kind
	switch {
	case kind == awsshapes.KindList:
		if !listQueryMembers[m.Name] {
			t.Errorf("list query member %s is not in listQueryMembers", m.Name)
		}
	case kind == awsshapes.KindBoolean:
		if !boolQueryMembers[m.Name] {
			t.Errorf("boolean query member %s is not in boolQueryMembers", m.Name)
		}
	case kind.IsNumber():
		if !intQueryMembers[m.Name] {
			t.Errorf("numeric query member %s is not in intQueryMembers", m.Name)
		}
	case kind == awsshapes.KindString || kind == awsshapes.KindEnum:
		if listQueryMembers[m.Name] || boolQueryMembers[m.Name] || intQueryMembers[m.Name] {
			t.Errorf("string query member %s is listed as another type", m.Name)
		}
	default:
		t.Errorf("query member %s has kind %v the adapter does not convert", m.Name, kind)
	}
}

// TestRESTDocument_foldsOnlyDeclaredQueryParameters checks that a query
// parameter the binding does not declare never reaches the typed input, while a
// declared one lands under its member name.
func TestRESTDocument_foldsOnlyDeclaredQueryParameters(t *testing.T) {
	// Given: ListQueryExecutions' declared query members and a request with a stray one
	queries, err := queryMembers("ListQueryExecutions")
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/query-executions?WorkGroup=wg&MaxResults=5&Stray=1", nil)

	// When: the document is built
	doc, aerr := restDocument(r, nil, queries)

	// Then: the declared members are folded, typed, and the stray one is not
	if aerr != nil {
		t.Fatalf("restDocument: %v", aerr)
	}
	if doc["WorkGroup"] != "wg" || doc["MaxResults"] != 5 {
		t.Errorf("declared members = %v, want WorkGroup=wg MaxResults=5", doc)
	}
	if _, stray := doc["Stray"]; stray {
		t.Errorf("document carries the undeclared parameter: %v", doc)
	}
}
