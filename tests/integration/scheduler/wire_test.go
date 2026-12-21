package scheduler_test

import (
	"net/http"
	"testing"

	"github.com/overcast-sh/overcast/tests/helpers"
)

func putWireSchedule(t *testing.T, srv *helpers.TestServer, name string, extra map[string]any) {
	t.Helper()
	body := map[string]any{
		"ScheduleExpression": "rate(1 hour)",
		"FlexibleTimeWindow": map[string]any{"Mode": "OFF"},
		"Target": map[string]any{
			"Arn":     "arn:aws:sqs:us-east-1:000000000000:q",
			"RoleArn": "arn:aws:iam::000000000000:role/scheduler-role",
		},
	}
	for k, v := range extra {
		body[k] = v
	}
	resp := schDo(t, srv, http.MethodPost, "/schedules/"+name, body)
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
}

// restJson1 writes a timestamp as a JSON number of epoch seconds, and an AWS
// SDK refuses a string there.
func TestSchedulerTimestamps_areEpochSecondNumbers(t *testing.T) {
	// Given: a schedule in a group
	srv := helpers.NewTestServer(t)
	createGroup(t, srv, "g1")
	putWireSchedule(t, srv, "s1", nil)

	// When: each read is decoded with the member typed as a number
	type stamps struct {
		CreationDate         float64 `json:"CreationDate"`
		LastModificationDate float64 `json:"LastModificationDate"`
	}
	var got stamps
	resp := schDo(t, srv, http.MethodGet, "/schedules/s1", nil)
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	helpers.DecodeJSON(t, resp, &got)

	var list struct {
		Schedules []stamps `json:"Schedules"`
	}
	lr := schDo(t, srv, http.MethodGet, "/schedules", nil)
	defer lr.Body.Close()
	helpers.AssertStatus(t, lr, http.StatusOK)
	helpers.DecodeJSON(t, lr, &list)

	var group stamps
	gr := schDo(t, srv, http.MethodGet, "/schedule-groups/g1", nil)
	defer gr.Body.Close()
	helpers.AssertStatus(t, gr, http.StatusOK)
	helpers.DecodeJSON(t, gr, &group)

	var groups struct {
		ScheduleGroups []stamps `json:"ScheduleGroups"`
	}
	lg := schDo(t, srv, http.MethodGet, "/schedule-groups", nil)
	defer lg.Body.Close()
	helpers.AssertStatus(t, lg, http.StatusOK)
	helpers.DecodeJSON(t, lg, &groups)

	// Then: every timestamp decoded as a number, and is a plausible epoch value
	all := append([]stamps{got, group}, append(list.Schedules, groups.ScheduleGroups...)...)
	if len(list.Schedules) == 0 || len(groups.ScheduleGroups) == 0 {
		t.Fatalf("lists were empty: %d schedules, %d groups", len(list.Schedules), len(groups.ScheduleGroups))
	}
	for i, s := range all {
		if s.CreationDate < 1e9 || s.LastModificationDate < 1e9 {
			t.Errorf("entry %d: CreationDate %v, LastModificationDate %v, want epoch seconds", i, s.CreationDate, s.LastModificationDate)
		}
	}
}

func TestGetSchedule_returnsAnExplicitZeroRetryAttempts(t *testing.T) {
	// Given: a schedule that asks for no retries
	srv := helpers.NewTestServer(t)
	putWireSchedule(t, srv, "noretry", map[string]any{
		"Target": map[string]any{
			"Arn":         "arn:aws:sqs:us-east-1:000000000000:q",
			"RoleArn":     "arn:aws:iam::000000000000:role/scheduler-role",
			"RetryPolicy": map[string]any{"MaximumRetryAttempts": 0, "MaximumEventAgeInSeconds": 86400},
		},
	})

	// When: it is read back
	resp := schDo(t, srv, http.MethodGet, "/schedules/noretry", nil)
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	var got struct {
		Target struct {
			RetryPolicy map[string]any `json:"RetryPolicy"`
		} `json:"Target"`
	}
	helpers.DecodeJSON(t, resp, &got)

	// Then: the 0 is present, distinguishable from an absent member
	if v, ok := got.Target.RetryPolicy["MaximumRetryAttempts"]; !ok || v != float64(0) {
		t.Fatalf("RetryPolicy = %v, want MaximumRetryAttempts 0 present", got.Target.RetryPolicy)
	}
	if got.Target.RetryPolicy["MaximumEventAgeInSeconds"] != float64(86400) {
		t.Errorf("RetryPolicy = %v, want MaximumEventAgeInSeconds 86400", got.Target.RetryPolicy)
	}
}

func TestGetSchedule_returnsActionAfterCompletion(t *testing.T) {
	// Given: schedules with and without ActionAfterCompletion
	srv := helpers.NewTestServer(t)
	putWireSchedule(t, srv, "del", map[string]any{"ActionAfterCompletion": "DELETE"})
	putWireSchedule(t, srv, "dflt", nil)

	// Then: DELETE is kept as given, and the default is NONE
	for name, want := range map[string]string{"del": "DELETE", "dflt": "NONE"} {
		resp := schDo(t, srv, http.MethodGet, "/schedules/"+name, nil)
		var got struct {
			ActionAfterCompletion string `json:"ActionAfterCompletion"`
		}
		helpers.DecodeJSON(t, resp, &got)
		resp.Body.Close()
		if got.ActionAfterCompletion != want {
			t.Errorf("%s: ActionAfterCompletion = %q, want %q", name, got.ActionAfterCompletion, want)
		}
	}
}
