package ecs_test

// describe_tags_and_delete_test.go — what Terraform's aws_ecs_* resources read
// back: tags from the Describe calls with include=TAGS (#2376), and the
// DRAINING to INACTIVE transition a destroy waits for (#2378).

import (
	"net/http"
	"testing"

	"github.com/overcast-sh/overcast/tests/helpers"
)

type ecsTag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

func tagsToMap(tags []ecsTag) map[string]string {
	m := make(map[string]string, len(tags))
	for _, tg := range tags {
		m[tg.Key] = tg.Value
	}
	return m
}

func requireTags(t *testing.T, what string, got []ecsTag, want map[string]string) {
	t.Helper()
	m := tagsToMap(got)
	if len(m) != len(want) {
		t.Fatalf("%s tags = %v, want %v", what, m, want)
	}
	for k, v := range want {
		if m[k] != v {
			t.Fatalf("%s tags = %v, want %v", what, m, want)
		}
	}
}

func ecsOK(t *testing.T, srv *helpers.TestServer, op string, body map[string]any) *http.Response {
	t.Helper()
	resp := ecsCall(t, srv, op, body)
	helpers.AssertStatus(t, resp, http.StatusOK)
	return resp
}

func TestDescribe_includeTagsReturnsTags(t *testing.T) {
	srv := helpers.NewTestServer(t)
	tags := []map[string]string{{"key": "Project", "value": "lockstay"}, {"key": "Env", "value": "dev"}}
	want := map[string]string{"Project": "lockstay", "Env": "dev"}

	ecsOK(t, srv, "CreateCluster", map[string]any{"clusterName": "tagged", "tags": tags}).Body.Close()
	ecsOK(t, srv, "RegisterTaskDefinition", map[string]any{
		"family":               "tagged-td",
		"tags":                 tags,
		"containerDefinitions": []map[string]any{{"name": "app", "image": "nginx:latest", "memory": 128}},
	}).Body.Close()
	ecsOK(t, srv, "CreateService", map[string]any{
		"cluster": "tagged", "serviceName": "tagged-svc", "taskDefinition": "tagged-td:1",
		"desiredCount": 0, "tags": tags,
	}).Body.Close()

	t.Run("cluster", func(t *testing.T) {
		resp := ecsOK(t, srv, "DescribeClusters", map[string]any{"clusters": []string{"tagged"}, "include": []string{"TAGS"}})
		defer resp.Body.Close()
		var out struct {
			Clusters []struct {
				Tags []ecsTag `json:"tags"`
			} `json:"clusters"`
		}
		helpers.DecodeJSON(t, resp, &out)
		if len(out.Clusters) != 1 {
			t.Fatalf("clusters = %d, want 1", len(out.Clusters))
		}
		requireTags(t, "cluster", out.Clusters[0].Tags, want)
	})

	t.Run("service", func(t *testing.T) {
		resp := ecsOK(t, srv, "DescribeServices", map[string]any{"cluster": "tagged", "services": []string{"tagged-svc"}, "include": []string{"TAGS"}})
		defer resp.Body.Close()
		var out struct {
			Services []struct {
				Tags []ecsTag `json:"tags"`
			} `json:"services"`
		}
		helpers.DecodeJSON(t, resp, &out)
		if len(out.Services) != 1 {
			t.Fatalf("services = %d, want 1", len(out.Services))
		}
		requireTags(t, "service", out.Services[0].Tags, want)
	})

	t.Run("task definition", func(t *testing.T) {
		resp := ecsOK(t, srv, "DescribeTaskDefinition", map[string]any{"taskDefinition": "tagged-td:1", "include": []string{"TAGS"}})
		defer resp.Body.Close()
		var out struct {
			Tags []ecsTag `json:"tags"`
		}
		helpers.DecodeJSON(t, resp, &out)
		requireTags(t, "task definition", out.Tags, want)
	})

	t.Run("tags are absent unless asked for", func(t *testing.T) {
		resp := ecsOK(t, srv, "DescribeClusters", map[string]any{"clusters": []string{"tagged"}})
		defer resp.Body.Close()
		var out struct {
			Clusters []struct {
				Tags []ecsTag `json:"tags"`
			} `json:"clusters"`
		}
		helpers.DecodeJSON(t, resp, &out)
		if len(out.Clusters) != 1 || len(out.Clusters[0].Tags) != 0 {
			t.Fatalf("expected no tags without include, got %+v", out.Clusters)
		}
	})

	t.Run("tags added later are read back", func(t *testing.T) {
		arn := "arn:aws:ecs:us-east-1:000000000000:cluster/tagged"
		ecsOK(t, srv, "TagResource", map[string]any{"resourceArn": arn, "tags": []map[string]string{{"key": "Late", "value": "yes"}}}).Body.Close()
		resp := ecsOK(t, srv, "DescribeClusters", map[string]any{"clusters": []string{"tagged"}, "include": []string{"TAGS"}})
		defer resp.Body.Close()
		var out struct {
			Clusters []struct {
				Tags []ecsTag `json:"tags"`
			} `json:"clusters"`
		}
		helpers.DecodeJSON(t, resp, &out)
		got := tagsToMap(out.Clusters[0].Tags)
		if got["Late"] != "yes" || got["Project"] != "lockstay" {
			t.Fatalf("cluster tags = %v", got)
		}
	})
}

// TestDeleteService_reachesInactive: a deleted service with no tasks left
// moves from DRAINING to INACTIVE, which is what `terraform destroy` waits for.
func TestDeleteService_reachesInactive(t *testing.T) {
	srv := helpers.NewTestServer(t)
	ecsOK(t, srv, "CreateCluster", map[string]any{"clusterName": "gone"}).Body.Close()
	ecsOK(t, srv, "RegisterTaskDefinition", map[string]any{
		"family":               "gone-td",
		"containerDefinitions": []map[string]any{{"name": "app", "image": "nginx:latest", "memory": 128}},
	}).Body.Close()
	ecsOK(t, srv, "CreateService", map[string]any{
		"cluster": "gone", "serviceName": "gone-svc", "taskDefinition": "gone-td:1", "desiredCount": 0,
	}).Body.Close()

	del := ecsOK(t, srv, "DeleteService", map[string]any{"cluster": "gone", "service": "gone-svc"})
	var delOut struct {
		Service struct {
			Status string `json:"status"`
		} `json:"service"`
	}
	helpers.DecodeJSON(t, del, &delOut)
	del.Body.Close()
	if delOut.Service.Status != "DRAINING" {
		t.Fatalf("DeleteService status = %q, want DRAINING", delOut.Service.Status)
	}

	resp := ecsOK(t, srv, "DescribeServices", map[string]any{"cluster": "gone", "services": []string{"gone-svc"}})
	defer resp.Body.Close()
	var out struct {
		Services []struct {
			Status string `json:"status"`
		} `json:"services"`
	}
	helpers.DecodeJSON(t, resp, &out)
	if len(out.Services) != 1 || out.Services[0].Status != "INACTIVE" {
		t.Fatalf("services after delete = %+v, want one INACTIVE", out.Services)
	}
}
