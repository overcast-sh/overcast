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
