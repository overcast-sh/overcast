package rds_test

import (
	"encoding/xml"
	"net/http"
	"net/url"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/overcast-sh/overcast/tests/helpers"
)

var dbiResourceIDPattern = regexp.MustCompile(`^db-[A-Z0-9]{26}$`)

type rdsInstanceIDs struct {
	Identifier string `xml:"DBInstanceIdentifier"`
	ResourceID string `xml:"DbiResourceId"`
}

func createResourceIDInstance(t *testing.T, srv *helpers.TestServer, id string) rdsInstanceIDs {
	t.Helper()
	resp := rdsQuery(t, srv, "CreateDBInstance", url.Values{
		"DBInstanceIdentifier": []string{id},
		"DBInstanceClass":      []string{"db.t3.micro"},
		"Engine":               []string{"postgres"},
		"MasterUsername":       []string{"admin"},
		"MasterUserPassword":   []string{"Password1!"},
		"AllocatedStorage":     []string{"20"},
	})
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	var out struct {
		XMLName xml.Name `xml:"CreateDBInstanceResponse"`
		Result  struct {
			DBInstance rdsInstanceIDs `xml:"DBInstance"`
		} `xml:"CreateDBInstanceResult"`
	}
	decodeXML(t, resp, &out)
	return out.Result.DBInstance
}

func describeResourceIDInstances(t *testing.T, srv *helpers.TestServer, params url.Values) []rdsInstanceIDs {
	t.Helper()
	resp := rdsQuery(t, srv, "DescribeDBInstances", params)
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	var out struct {
		XMLName xml.Name `xml:"DescribeDBInstancesResponse"`
		Result  struct {
			Items []rdsInstanceIDs `xml:"DBInstances>DBInstance"`
		} `xml:"DescribeDBInstancesResult"`
	}
	decodeXML(t, resp, &out)
	return out.Result.Items
}

// TestDBInstance_dbiResourceId: every response carries the instance's own
// DbiResourceId, stable across calls and distinct per instance (#2371).
// Terraform's aws_db_instance takes its resource ID from it.
func TestDBInstance_dbiResourceId(t *testing.T) {
	srv := helpers.NewTestServer(t)

	one := createResourceIDInstance(t, srv, "rid-one")
	two := createResourceIDInstance(t, srv, "rid-two")

	assert.Regexp(t, dbiResourceIDPattern, one.ResourceID)
	assert.Regexp(t, dbiResourceIDPattern, two.ResourceID)
	assert.NotEqual(t, one.ResourceID, two.ResourceID)

	got := describeResourceIDInstances(t, srv, url.Values{"DBInstanceIdentifier": []string{"rid-one"}})
	require.Len(t, got, 1)
	assert.Equal(t, one.ResourceID, got[0].ResourceID)
}

// TestDescribeDBInstances_dbiResourceIdFilter: the dbi-resource-id filter
// selects one instance, the way the Terraform provider reads it after create.
func TestDescribeDBInstances_dbiResourceIdFilter(t *testing.T) {
	srv := helpers.NewTestServer(t)
	createResourceIDInstance(t, srv, "flt-one")
	two := createResourceIDInstance(t, srv, "flt-two")

	got := describeResourceIDInstances(t, srv, url.Values{
		"Filters.Filter.1.Name":           []string{"dbi-resource-id"},
		"Filters.Filter.1.Values.Value.1": []string{two.ResourceID},
	})
	require.Len(t, got, 1)
	assert.Equal(t, "flt-two", got[0].Identifier)

	none := describeResourceIDInstances(t, srv, url.Values{
		"Filters.Filter.1.Name":           []string{"dbi-resource-id"},
		"Filters.Filter.1.Values.Value.1": []string{"db-ABCDEFGHIJKLMNOPQRSTUVWXYZ"},
	})
	assert.Empty(t, none)
}
