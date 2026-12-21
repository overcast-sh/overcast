package athena_test

// restJson1 requests, built from the model's @http bindings the way botocore
// >= 1.44.17 and AWS CLI v2 >= 2.43.1 send them: the operation is the method
// and path, the labels are path segments, the query members are the query
// string and the rest is the JSON body. Every request is signed for the
// "athena" service because that scope is how the router tells Athena's
// /workgroups from an S3 bucket of the same name.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/overcast-sh/overcast/tests/helpers"
)

const restAuthorization = "AWS4-HMAC-SHA256 Credential=test/20260101/us-east-1/athena/aws4_request, SignedHeaders=host;x-amz-date, Signature=00"

type restResult struct {
	status int
	header http.Header
	body   map[string]any
	raw    string
}

// restCall sends one restJson1 request. body is marshalled to JSON when
// non-nil; the response body is decoded when it is a JSON object.
func restCall(t *testing.T, srv *helpers.TestServer, method, path string, body any) restResult {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal %s %s: %v", method, path, err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, srv.URL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", restAuthorization)
	req.Header.Set("X-Amz-Date", "20260101T000000Z")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := restResult{status: resp.StatusCode, header: resp.Header, raw: string(raw)}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out.body)
	}
	return out
}

func wantRESTStatus(t *testing.T, what string, got restResult, want int) {
	t.Helper()
	if got.status != want {
		t.Fatalf("%s: status = %d, want %d; body %s", what, got.status, want, got.raw)
	}
}

func TestRESTJSON_listEngineVersions(t *testing.T) {
	// Given: a server
	srv := helpers.NewTestServer(t)

	// When: the bare GET the current SDKs send is made
	got := restCall(t, srv, http.MethodGet, "/engine-versions", nil)

	// Then: Athena answers with its engine versions, as JSON, not S3's NoSuchBucket
	wantRESTStatus(t, "ListEngineVersions", got, http.StatusOK)
	if ct := got.header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	versions, _ := got.body["EngineVersions"].([]any)
	if len(versions) == 0 {
		t.Fatalf("EngineVersions empty: %s", got.raw)
	}
}

func TestRESTJSON_workGroupLifecycle(t *testing.T) {
	srv := helpers.NewTestServer(t)

	// When: a work group is created with a body, read, listed, updated and deleted
	wantRESTStatus(t, "CreateWorkGroup", restCall(t, srv, http.MethodPost, "/workgroups", map[string]any{
		"Name":        "rest-wg",
		"Description": "created over restJson1",
		"Tags":        []map[string]string{{"Key": "env", "Value": "test"}},
	}), http.StatusOK)

	got := restCall(t, srv, http.MethodGet, "/workgroups/rest-wg", nil)
	wantRESTStatus(t, "GetWorkGroup", got, http.StatusOK)
	wg, _ := got.body["WorkGroup"].(map[string]any)
	if wg["Name"] != "rest-wg" || wg["Description"] != "created over restJson1" {
		t.Fatalf("GetWorkGroup body = %s", got.raw)
	}

	list := restCall(t, srv, http.MethodGet, "/workgroups", nil)
	wantRESTStatus(t, "ListWorkGroups", list, http.StatusOK)
	if !strings.Contains(list.raw, `"rest-wg"`) {
		t.Errorf("ListWorkGroups misses rest-wg: %s", list.raw)
	}

	wantRESTStatus(t, "UpdateWorkGroup", restCall(t, srv, http.MethodPatch, "/workgroups/rest-wg", map[string]any{
		"Description": "updated",
	}), http.StatusOK)
	got = restCall(t, srv, http.MethodGet, "/workgroups/rest-wg", nil)
	if wg, _ := got.body["WorkGroup"].(map[string]any); wg["Description"] != "updated" {
		t.Errorf("Description after update = %v", wg["Description"])
	}

	wantRESTStatus(t, "DeleteWorkGroup", restCall(t, srv, http.MethodDelete, "/workgroups/rest-wg?RecursiveDeleteOption=true", nil), http.StatusOK)

	// Then: the work group is gone, reported in restJson1's error shape
	gone := restCall(t, srv, http.MethodGet, "/workgroups/rest-wg", nil)
	wantRESTStatus(t, "GetWorkGroup after delete", gone, http.StatusBadRequest)
	if got := gone.header.Get("X-Amzn-Errortype"); got != "InvalidRequestException" {
		t.Errorf("X-Amzn-Errortype = %q, want InvalidRequestException", got)
	}
	if msg, _ := gone.body["message"].(string); !strings.Contains(msg, "rest-wg") {
		t.Errorf("error message = %q", msg)
	}
}

func TestRESTJSON_queryExecutionLifecycle(t *testing.T) {
	srv := helpers.NewTestServer(t)

	// When: a query is started with a body, then read, listed, fetched and stopped
	start := restCall(t, srv, http.MethodPost, "/query-executions", map[string]any{
		"QueryString":         "SELECT 1",
		"ResultConfiguration": map[string]any{"OutputLocation": "s3://athena-results/"},
	})
	wantRESTStatus(t, "StartQueryExecution", start, http.StatusOK)
	id, _ := start.body["QueryExecutionId"].(string)
	if id == "" {
		t.Fatalf("StartQueryExecution body = %s", start.raw)
	}

	got := restCall(t, srv, http.MethodGet, "/query-executions/"+id, nil)
	wantRESTStatus(t, "GetQueryExecution", got, http.StatusOK)
	if qe, _ := got.body["QueryExecution"].(map[string]any); qe["QueryExecutionId"] != id {
		t.Fatalf("GetQueryExecution body = %s", got.raw)
	}

	list := restCall(t, srv, http.MethodGet, "/query-executions?WorkGroup=primary&MaxResults=10", nil)
	wantRESTStatus(t, "ListQueryExecutions", list, http.StatusOK)
	if !strings.Contains(list.raw, id) {
		t.Errorf("ListQueryExecutions misses %s: %s", id, list.raw)
	}

	res := restCall(t, srv, http.MethodGet, "/query-executions/"+id+"/results?MaxResults=5", nil)
	wantRESTStatus(t, "GetQueryResults", res, http.StatusOK)
	if _, ok := res.body["ResultSet"]; !ok {
		t.Errorf("GetQueryResults has no ResultSet: %s", res.raw)
	}

	batch := restCall(t, srv, http.MethodPost, "/batch-get-query-executions", map[string]any{"QueryExecutionIds": []string{id}})
	wantRESTStatus(t, "BatchGetQueryExecution", batch, http.StatusOK)

	wantRESTStatus(t, "StopQueryExecution", restCall(t, srv, http.MethodPost, "/query-executions/"+id+"/stop", nil), http.StatusOK)
}

func TestRESTJSON_namedQueriesAndPreparedStatements(t *testing.T) {
	srv := helpers.NewTestServer(t)

	created := restCall(t, srv, http.MethodPost, "/named-queries", map[string]any{
		"Name": "nq", "Database": "default", "QueryString": "SELECT 1", "WorkGroup": "primary",
	})
	wantRESTStatus(t, "CreateNamedQuery", created, http.StatusOK)
	id, _ := created.body["NamedQueryId"].(string)
	if id == "" {
		t.Fatalf("CreateNamedQuery body = %s", created.raw)
	}
	wantRESTStatus(t, "GetNamedQuery", restCall(t, srv, http.MethodGet, "/named-queries/"+id, nil), http.StatusOK)
	list := restCall(t, srv, http.MethodGet, "/named-queries?WorkGroup=primary", nil)
	wantRESTStatus(t, "ListNamedQueries", list, http.StatusOK)
	if !strings.Contains(list.raw, id) {
		t.Errorf("ListNamedQueries misses %s: %s", id, list.raw)
	}
	wantRESTStatus(t, "UpdateNamedQuery", restCall(t, srv, http.MethodPatch, "/named-queries/"+id, map[string]any{
		"Name": "nq2", "QueryString": "SELECT 2",
	}), http.StatusOK)
	wantRESTStatus(t, "BatchGetNamedQuery", restCall(t, srv, http.MethodPost, "/batch-get-named-queries", map[string]any{"NamedQueryIds": []string{id}}), http.StatusOK)
	wantRESTStatus(t, "DeleteNamedQuery", restCall(t, srv, http.MethodDelete, "/named-queries/"+id, nil), http.StatusOK)

	wantRESTStatus(t, "CreatePreparedStatement", restCall(t, srv, http.MethodPost, "/workgroups/primary/prepared-statements", map[string]any{
		"StatementName": "ps", "QueryStatement": "SELECT ?",
	}), http.StatusOK)
	wantRESTStatus(t, "GetPreparedStatement", restCall(t, srv, http.MethodGet, "/workgroups/primary/prepared-statements/ps", nil), http.StatusOK)
	wantRESTStatus(t, "ListPreparedStatements", restCall(t, srv, http.MethodGet, "/workgroups/primary/prepared-statements", nil), http.StatusOK)
	wantRESTStatus(t, "UpdatePreparedStatement", restCall(t, srv, http.MethodPatch, "/workgroups/primary/prepared-statements/ps", map[string]any{
		"QueryStatement": "SELECT ?, ?",
	}), http.StatusOK)
	wantRESTStatus(t, "BatchGetPreparedStatement", restCall(t, srv, http.MethodPost, "/workgroups/primary/batch-get-prepared-statements", map[string]any{
		"PreparedStatementNames": []string{"ps"},
	}), http.StatusOK)
	wantRESTStatus(t, "DeletePreparedStatement", restCall(t, srv, http.MethodDelete, "/workgroups/primary/prepared-statements/ps", nil), http.StatusOK)

	gone := restCall(t, srv, http.MethodGet, "/workgroups/primary/prepared-statements/ps", nil)
	wantRESTStatus(t, "GetPreparedStatement after delete", gone, http.StatusBadRequest)
	if got := gone.header.Get("X-Amzn-Errortype"); got != "ResourceNotFoundException" {
		t.Errorf("X-Amzn-Errortype = %q, want ResourceNotFoundException", got)
	}
}

func TestRESTJSON_dataCatalogsAndMetadata(t *testing.T) {
	srv := helpers.NewTestServer(t)

	wantRESTStatus(t, "CreateDataCatalog", restCall(t, srv, http.MethodPost, "/data-catalogs", map[string]any{
		"Name": "rest-cat", "Type": "GLUE", "Parameters": map[string]string{"catalog-id": "000000000000"},
	}), http.StatusOK)
	got := restCall(t, srv, http.MethodGet, "/data-catalogs/rest-cat", nil)
	wantRESTStatus(t, "GetDataCatalog", got, http.StatusOK)
	if dc, _ := got.body["DataCatalog"].(map[string]any); dc["Name"] != "rest-cat" {
		t.Fatalf("GetDataCatalog body = %s", got.raw)
	}
	wantRESTStatus(t, "ListDataCatalogs", restCall(t, srv, http.MethodGet, "/data-catalogs", nil), http.StatusOK)
	wantRESTStatus(t, "UpdateDataCatalog", restCall(t, srv, http.MethodPatch, "/data-catalogs/rest-cat", map[string]any{
		"Type": "GLUE", "Description": "d", "Parameters": map[string]string{"catalog-id": "000000000000"},
	}), http.StatusOK)
	wantRESTStatus(t, "ListDatabases", restCall(t, srv, http.MethodGet, "/data-catalogs/AwsDataCatalog/databases", nil), http.StatusOK)
	// The Glue catalog is empty, so the database is reported missing in restJson1's shape.
	missing := restCall(t, srv, http.MethodGet, "/data-catalogs/AwsDataCatalog/databases/nodb/tables", nil)
	wantRESTStatus(t, "ListTableMetadata", missing, http.StatusBadRequest)
	if missing.header.Get("X-Amzn-Errortype") == "" {
		t.Error("ListTableMetadata error carries no X-Amzn-Errortype")
	}
	wantRESTStatus(t, "DeleteDataCatalog", restCall(t, srv, http.MethodDelete, "/data-catalogs/rest-cat", nil), http.StatusOK)
}

func TestRESTJSON_tags(t *testing.T) {
	srv := helpers.NewTestServer(t)
	wantRESTStatus(t, "CreateWorkGroup", restCall(t, srv, http.MethodPost, "/workgroups", map[string]any{"Name": "tagged-rest"}), http.StatusOK)
	// SDKs percent-encode the ARN into one path segment.
	path := "/tags/" + url.PathEscape("arn:aws:athena:us-east-1:000000000000:workgroup/tagged-rest")

	wantRESTStatus(t, "TagResource", restCall(t, srv, http.MethodPost, path, map[string]any{
		"Tags": []map[string]string{{"Key": "a", "Value": "1"}, {"Key": "b", "Value": "2"}},
	}), http.StatusOK)
	list := restCall(t, srv, http.MethodGet, path, nil)
	wantRESTStatus(t, "ListTagsForResource", list, http.StatusOK)
	if tags, _ := list.body["Tags"].([]any); len(tags) != 2 {
		t.Fatalf("ListTagsForResource body = %s", list.raw)
	}
	wantRESTStatus(t, "UntagResource", restCall(t, srv, http.MethodDelete, path+"?TagKeys=a", nil), http.StatusOK)
	list = restCall(t, srv, http.MethodGet, path, nil)
	if tags, _ := list.body["Tags"].([]any); len(tags) != 1 {
		t.Fatalf("tags after untag = %s", list.raw)
	}
}

func TestRESTJSON_malformedBodyIsAClientError(t *testing.T) {
	srv := helpers.NewTestServer(t)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/workgroups", strings.NewReader("{not json"))
	req.Header.Set("Authorization", restAuthorization)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusBadRequest)
	if resp.Header.Get("X-Amzn-Errortype") == "" {
		t.Error("missing X-Amzn-Errortype")
	}
}

func TestRESTJSON_awsJson11StillServed(t *testing.T) {
	// Given: the awsJson1.1 wire older SDKs use
	srv := helpers.NewTestServer(t)

	// When: ListEngineVersions arrives with X-Amz-Target
	resp := athenaCall(t, srv, "ListEngineVersions", map[string]any{})
	defer resp.Body.Close()

	// Then: it is still answered
	helpers.AssertStatus(t, resp, http.StatusOK)
}
