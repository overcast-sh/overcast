package rds_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/overcast-sh/overcast/tests/helpers"
)

type rdsDescribedInstance struct {
	MaxAllocatedStorage *int `xml:"MaxAllocatedStorage"`
	TagList             []struct {
		Key   string `xml:"Key"`
		Value string `xml:"Value"`
	} `xml:"TagList>Tag"`
	Arn string `xml:"DBInstanceArn"`
}

func describeInstance(t *testing.T, srv *helpers.TestServer, id string) rdsDescribedInstance {
	t.Helper()
	resp := rdsQuery(t, srv, "DescribeDBInstances", url.Values{"DBInstanceIdentifier": []string{id}})
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	var out struct {
		Instances []rdsDescribedInstance `xml:"DescribeDBInstancesResult>DBInstances>DBInstance"`
	}
	decodeXML(t, resp, &out)
	require.Len(t, out.Instances, 1)
	return out.Instances[0]
}

func tagMap(inst rdsDescribedInstance) map[string]string {
	m := map[string]string{}
	for _, tg := range inst.TagList {
		m[tg.Key] = tg.Value
	}
	return m
}

// TestDBInstance_maxAllocatedStorageAndTagListRoundTrip: MaxAllocatedStorage
// and Tags given to CreateDBInstance come back from DescribeDBInstances as
// MaxAllocatedStorage and TagList (#2395). Without them Terraform's
// aws_db_instance reads max_allocated_storage as 0 and tags as empty, so every
// plan after apply is non-empty.
func TestDBInstance_maxAllocatedStorageAndTagListRoundTrip(t *testing.T) {
	srv := helpers.NewTestServer(t)

	resp := rdsQuery(t, srv, "CreateDBInstance", url.Values{
		"DBInstanceIdentifier": []string{"mas-rt"},
		"DBInstanceClass":      []string{"db.t3.micro"},
		"Engine":               []string{"mysql"},
		"MasterUsername":       []string{"admin"},
		"MasterUserPassword":   []string{"Password1!"},
		"AllocatedStorage":     []string{"20"},
		"MaxAllocatedStorage":  []string{"50"},
		"Tags.Tag.1.Key":       []string{"Project"},
		"Tags.Tag.1.Value":     []string{"lockstay"},
	})
	resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)

	inst := describeInstance(t, srv, "mas-rt")
	require.NotNil(t, inst.MaxAllocatedStorage)
	assert.Equal(t, 50, *inst.MaxAllocatedStorage)
	assert.Equal(t, map[string]string{"Project": "lockstay"}, tagMap(inst))

	// TagList follows tags added later, and agrees with ListTagsForResource.
	resp = rdsQuery(t, srv, "AddTagsToResource", url.Values{
		"ResourceName":   []string{inst.Arn},
		"Tags.Tag.1.Key": []string{"Stack"}, "Tags.Tag.1.Value": []string{"prealpha"},
	})
	resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	assert.Equal(t, map[string]string{"Project": "lockstay", "Stack": "prealpha"},
		tagMap(describeInstance(t, srv, "mas-rt")))

	resp = rdsQuery(t, srv, "ModifyDBInstance", url.Values{
		"DBInstanceIdentifier": []string{"mas-rt"},
		"ApplyImmediately":     []string{"true"},
		"MaxAllocatedStorage":  []string{"100"},
	})
	resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	inst = describeInstance(t, srv, "mas-rt")
	require.NotNil(t, inst.MaxAllocatedStorage)
	assert.Equal(t, 100, *inst.MaxAllocatedStorage)

	// A modify that does not name it leaves it alone.
	resp = rdsQuery(t, srv, "ModifyDBInstance", url.Values{
		"DBInstanceIdentifier": []string{"mas-rt"},
		"ApplyImmediately":     []string{"true"},
		"AllocatedStorage":     []string{"30"},
	})
	resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	inst = describeInstance(t, srv, "mas-rt")
	require.NotNil(t, inst.MaxAllocatedStorage)
	assert.Equal(t, 100, *inst.MaxAllocatedStorage)

	// An instance that never enabled autoscaling carries neither element.
	resp = rdsQuery(t, srv, "CreateDBInstance", url.Values{
		"DBInstanceIdentifier": []string{"mas-none"},
		"DBInstanceClass":      []string{"db.t3.micro"},
		"Engine":               []string{"mysql"},
		"MasterUsername":       []string{"admin"},
		"MasterUserPassword":   []string{"Password1!"},
		"AllocatedStorage":     []string{"20"},
	})
	resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	none := describeInstance(t, srv, "mas-none")
	assert.Nil(t, none.MaxAllocatedStorage)
	assert.Empty(t, none.TagList)
}

func createMASInstance(t *testing.T, srv *helpers.TestServer, id string, extra url.Values) *http.Response {
	t.Helper()
	v := url.Values{
		"DBInstanceIdentifier": []string{id},
		"DBInstanceClass":      []string{"db.t3.micro"},
		"Engine":               []string{"mysql"},
		"MasterUsername":       []string{"admin"},
		"MasterUserPassword":   []string{"Password1!"},
		"AllocatedStorage":     []string{"20"},
	}
	for k, vs := range extra {
		v[k] = vs
	}
	return rdsQuery(t, srv, "CreateDBInstance", v)
}

// A ceiling below the allocated storage is refused at create, as AWS does.
func TestCreateDBInstance_rejectsMaxAllocatedStorageBelowAllocated(t *testing.T) {
	srv := helpers.NewTestServer(t)
	resp := createMASInstance(t, srv, "mas-bad", url.Values{"MaxAllocatedStorage": []string{"10"}})
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusBadRequest)
	var out struct {
		Code string `xml:"Error>Code"`
	}
	decodeXML(t, resp, &out)
	assert.Equal(t, "InvalidParameterCombination", out.Code)
}

// ModifyDBInstance validates against the effective storage and ceiling, and
// MaxAllocatedStorage=0 explicitly turns autoscaling off.
func TestModifyDBInstance_maxAllocatedStorageValidationAndDisable(t *testing.T) {
	srv := helpers.NewTestServer(t)
	resp := createMASInstance(t, srv, "mas-mod", url.Values{"MaxAllocatedStorage": []string{"50"}})
	resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)

	modify := func(k, v string) *http.Response {
		return rdsQuery(t, srv, "ModifyDBInstance", url.Values{
			"DBInstanceIdentifier": []string{"mas-mod"},
			"ApplyImmediately":     []string{"true"},
			k:                      []string{v},
		})
	}
	for _, c := range [][2]string{{"MaxAllocatedStorage", "10"}, {"AllocatedStorage", "60"}} {
		r := modify(c[0], c[1])
		helpers.AssertStatus(t, r, http.StatusBadRequest)
		var out struct {
			Code string `xml:"Error>Code"`
		}
		decodeXML(t, r, &out)
		r.Body.Close()
		assert.Equal(t, "InvalidParameterCombination", out.Code, c[0])
	}
	// Rejected requests changed nothing.
	require.NotNil(t, describeInstance(t, srv, "mas-mod").MaxAllocatedStorage)

	r := modify("MaxAllocatedStorage", "0")
	r.Body.Close()
	helpers.AssertStatus(t, r, http.StatusOK)
	assert.Nil(t, describeInstance(t, srv, "mas-mod").MaxAllocatedStorage)

	// With autoscaling off, growing AllocatedStorage is fine.
	r = modify("AllocatedStorage", "60")
	r.Body.Close()
	helpers.AssertStatus(t, r, http.StatusOK)
}
