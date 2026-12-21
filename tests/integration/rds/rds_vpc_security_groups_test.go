package rds_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/overcast-sh/overcast/tests/helpers"
)

type rdsVpcSGMembership struct {
	ID     string `xml:"VpcSecurityGroupId"`
	Status string `xml:"Status"`
}

type rdsVpcSGDescribe struct {
	Result struct {
		Instances []struct {
			Groups []rdsVpcSGMembership `xml:"VpcSecurityGroups>VpcSecurityGroupMembership"`
		} `xml:"DBInstances>DBInstance"`
	} `xml:"DescribeDBInstancesResult"`
}

func describeInstanceSecurityGroups(t *testing.T, srv *helpers.TestServer, id string) []rdsVpcSGMembership {
	t.Helper()
	resp := rdsQuery(t, srv, "DescribeDBInstances", url.Values{"DBInstanceIdentifier": []string{id}})
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	var out rdsVpcSGDescribe
	decodeXML(t, resp, &out)
	require.Len(t, out.Result.Instances, 1)
	return out.Result.Instances[0].Groups
}

// TestDBInstance_vpcSecurityGroupsRoundTrip: VpcSecurityGroupIds given to
// CreateDBInstance and ModifyDBInstance come back from DescribeDBInstances as
// VpcSecurityGroupMembership entries with Status "active" (#2387). Without
// them, Terraform's aws_db_instance.vpc_security_group_ids reads back empty
// and every plan after apply is non-empty.
func TestDBInstance_vpcSecurityGroupsRoundTrip(t *testing.T) {
	srv := helpers.NewTestServer(t)

	resp := rdsQuery(t, srv, "CreateDBInstance", url.Values{
		"DBInstanceIdentifier": []string{"sg-rt"},
		"DBInstanceClass":      []string{"db.t3.micro"},
		"Engine":               []string{"mysql"},
		"MasterUsername":       []string{"admin"},
		"MasterUserPassword":   []string{"Password1!"},
		"AllocatedStorage":     []string{"20"},
		"VpcSecurityGroupIds.VpcSecurityGroupId.1": []string{"sg-aaa"},
		"VpcSecurityGroupIds.VpcSecurityGroupId.2": []string{"sg-bbb"},
	})
	resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)

	groups := describeInstanceSecurityGroups(t, srv, "sg-rt")
	assert.Equal(t, []rdsVpcSGMembership{{"sg-aaa", "active"}, {"sg-bbb", "active"}}, groups)

	resp = rdsQuery(t, srv, "ModifyDBInstance", url.Values{
		"DBInstanceIdentifier":                     []string{"sg-rt"},
		"ApplyImmediately":                         []string{"true"},
		"VpcSecurityGroupIds.VpcSecurityGroupId.1": []string{"sg-ccc"},
	})
	resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)

	groups = describeInstanceSecurityGroups(t, srv, "sg-rt")
	assert.Equal(t, []rdsVpcSGMembership{{"sg-ccc", "active"}}, groups)

	// A modify that names no groups leaves them alone.
	resp = rdsQuery(t, srv, "ModifyDBInstance", url.Values{
		"DBInstanceIdentifier": []string{"sg-rt"},
		"ApplyImmediately":     []string{"true"},
		"AllocatedStorage":     []string{"30"},
	})
	resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	assert.Equal(t, []rdsVpcSGMembership{{"sg-ccc", "active"}}, describeInstanceSecurityGroups(t, srv, "sg-rt"))
}
