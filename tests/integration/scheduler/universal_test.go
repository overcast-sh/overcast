// Scheduler universal target integration tests (issue #2357).
//
// A universal target, arn:aws:scheduler:::aws-sdk:<service>:<action>, calls an
// AWS API action with the schedule's Input as its parameters. These tests fire
// real schedules at the emulated RDS and ECS and read the result back from
// them, on the injected clock.
package scheduler_test

import (
	"encoding/xml"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/overcast-sh/overcast/tests/helpers"
)

// rdsInstanceStatus returns DBInstanceStatus for one instance.
func rdsInstanceStatus(t *testing.T, srv *helpers.TestServer, id string) string {
	t.Helper()
	resp := rdsQueryForScheduler(t, srv, "DescribeDBInstances", url.Values{"DBInstanceIdentifier": {id}})
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	var out struct {
		XMLName xml.Name `xml:"DescribeDBInstancesResponse"`
		Result  struct {
			Items []struct {
				Status string `xml:"DBInstanceStatus"`
			} `xml:"DBInstances>DBInstance"`
		} `xml:"DescribeDBInstancesResult"`
	}
	require.NoError(t, xml.NewDecoder(resp.Body).Decode(&out))
	require.Len(t, out.Result.Items, 1)
	return out.Result.Items[0].Status
}

func rdsQueryForScheduler(t *testing.T, srv *helpers.TestServer, action string, params url.Values) *http.Response {
	t.Helper()
	params.Set("Action", action)
	params.Set("Version", "2014-10-31")
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/", strings.NewReader(params.Encode()))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	return resp
}

// waitFor polls until cond holds, in wall-clock time: the firing runs on a
// delivery worker, not on the goroutine that advanced the mock clock.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestSchedule_universalTargetStopsAndStartsRDSInstance(t *testing.T) {
	// Given: an available DB instance and a schedule that stops it
	srv := helpers.NewTestServer(t, helpers.WithMockClock())
	resp := rdsQueryForScheduler(t, srv, "CreateDBInstance", url.Values{
		"DBInstanceIdentifier": {"nightly-db"}, "Engine": {"mysql"},
		"MasterUsername": {"admin"}, "MasterUserPassword": {"Password1!"},
	})
	resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	srv.AdvanceClock(time.Second)
	require.Equal(t, "available", rdsInstanceStatus(t, srv, "nightly-db"))

	createScheduleWithTarget(t, srv, "nightly-stop", map[string]any{
		"Arn":     "arn:aws:scheduler:::aws-sdk:rds:stopDBInstance",
		"RoleArn": "arn:aws:iam::000000000000:role/scheduler",
		"Input":   `{"DBInstanceIdentifier":"nightly-db"}`,
	})

	// When: the schedule fires
	fireOnce(t, srv)

	// Then: the instance is stopping, and stopped once its transition runs
	waitFor(t, "the instance to leave available", func() bool {
		return rdsInstanceStatus(t, srv, "nightly-db") != "available"
	})
	srv.AdvanceClock(time.Second)
	assert.Equal(t, "stopped", rdsInstanceStatus(t, srv, "nightly-db"))

	// And: a start schedule brings it back
	createScheduleWithTarget(t, srv, "morning-start", map[string]any{
		"Arn":     "arn:aws:scheduler:::aws-sdk:rds:startDBInstance",
		"RoleArn": "arn:aws:iam::000000000000:role/scheduler",
		"Input":   `{"DBInstanceIdentifier":"nightly-db"}`,
	})
	fireOnce(t, srv)
	waitFor(t, "the instance to leave stopped", func() bool {
		return rdsInstanceStatus(t, srv, "nightly-db") != "stopped"
	})
	srv.AdvanceClock(time.Second)
	assert.Equal(t, "available", rdsInstanceStatus(t, srv, "nightly-db"))
}

func TestSchedule_universalTargetAcceptsSDKFieldNames(t *testing.T) {
	// EventBridge Scheduler's universal target takes the SDK's field names
	// (DbInstanceIdentifier), not the API's (DBInstanceIdentifier); both work.
	for _, spelling := range []string{"DbInstanceIdentifier", "DBInstanceIdentifier"} {
		t.Run(spelling, func(t *testing.T) {
			// Given: an available DB instance and a schedule that stops it
			srv := helpers.NewTestServer(t, helpers.WithMockClock())
			resp := rdsQueryForScheduler(t, srv, "CreateDBInstance", url.Values{
				"DBInstanceIdentifier": {"sdk-db"}, "Engine": {"mysql"},
				"MasterUsername": {"admin"}, "MasterUserPassword": {"Password1!"},
			})
			resp.Body.Close()
			helpers.AssertStatus(t, resp, http.StatusOK)
			srv.AdvanceClock(time.Second)
			require.Equal(t, "available", rdsInstanceStatus(t, srv, "sdk-db"))

			createScheduleWithTarget(t, srv, "sdk-stop", map[string]any{
				"Arn":     "arn:aws:scheduler:::aws-sdk:rds:stopDBInstance",
				"RoleArn": "arn:aws:iam::000000000000:role/scheduler",
				"Input":   `{"` + spelling + `":"sdk-db"}`,
			})

			// When: the schedule fires
			fireOnce(t, srv)

			// Then: the instance is stopped
			waitFor(t, "the instance to leave available", func() bool {
				return rdsInstanceStatus(t, srv, "sdk-db") != "available"
			})
		})
	}
}

func TestSchedule_universalTargetScalesECSServiceToZero(t *testing.T) {
	// Given: an ECS service running two tasks and a schedule that scales it to zero
	srv := helpers.NewTestServer(t, helpers.WithMockClock())
	for op, body := range map[string]map[string]any{
		"CreateCluster": {"clusterName": "night"},
		"RegisterTaskDefinition": {"family": "night-task", "containerDefinitions": []map[string]any{
			{"name": "app", "image": "nginx:latest"}}},
	} {
		resp := jsonCallForScheduler(t, srv, "AmazonEC2ContainerServiceV20141113."+op, body)
		resp.Body.Close()
		helpers.AssertStatus(t, resp, http.StatusOK)
	}
	resp := jsonCallForScheduler(t, srv, "AmazonEC2ContainerServiceV20141113.CreateService", map[string]any{
		"cluster": "night", "serviceName": "web", "taskDefinition": "night-task:1", "desiredCount": 2,
	})
	resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)

	createScheduleWithTarget(t, srv, "scale-down", map[string]any{
		"Arn":     "arn:aws:scheduler:::aws-sdk:ecs:updateService",
		"RoleArn": "arn:aws:iam::000000000000:role/scheduler",
		"Input":   `{"Cluster":"night","Service":"web","DesiredCount":0}`,
	})

	// When: the schedule fires
	fireOnce(t, srv)

	// Then: the service's desired count is 0
	desired := func() int {
		resp := jsonCallForScheduler(t, srv, "AmazonEC2ContainerServiceV20141113.DescribeServices", map[string]any{
			"cluster": "night", "services": []string{"web"},
		})
		defer resp.Body.Close()
		var out struct {
			Services []struct {
				DesiredCount int `json:"desiredCount"`
			} `json:"services"`
		}
		helpers.DecodeJSON(t, resp, &out)
		require.Len(t, out.Services, 1)
		return out.Services[0].DesiredCount
	}
	waitFor(t, "desiredCount to reach 0", func() bool { return desired() == 0 })
}

func TestCreateSchedule_universalTargetRejections(t *testing.T) {
	cases := []struct {
		name, arn, input, wantMessage string
	}{
		{"not an AWS action", "arn:aws:scheduler:::aws-sdk:rds:noSuchAction", `{}`, "is not a universal target"},
		{"pascal-case action", "arn:aws:scheduler:::aws-sdk:rds:StopDBInstance", `{}`, "is not a universal target"},
		{"service not emulated", "arn:aws:scheduler:::aws-sdk:quicksight:listUsers", `{}`, "does not emulate"},
		{"unknown parameter", "arn:aws:scheduler:::aws-sdk:rds:stopDBInstance", `{"Nope":1}`, `is not a parameter of StopDBInstance`},
		{"input not an object", "arn:aws:scheduler:::aws-sdk:rds:stopDBInstance", `[1]`, "Input must be a JSON object"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Given: a server and a schedule whose universal target cannot fire
			srv := helpers.NewTestServer(t, helpers.WithMockClock())

			// When: the schedule is created
			resp := schDo(t, srv, http.MethodPost, "/schedules/bad", map[string]any{
				"ScheduleExpression": "rate(1 minute)",
				"FlexibleTimeWindow": map[string]any{"Mode": "OFF"},
				"Target":             map[string]any{"Arn": tc.arn, "RoleArn": "arn:aws:iam::000000000000:role/r", "Input": tc.input},
			})
			defer resp.Body.Close()

			// Then: it is a ValidationException that says why
			helpers.AssertStatus(t, resp, http.StatusBadRequest)
			assert.Contains(t, helpers.ReadBody(t, resp), tc.wantMessage)
		})
	}
}
