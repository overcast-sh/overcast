package ec2_test

import (
	"encoding/xml"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/overcast-sh/overcast/tests/helpers"
)

func createVPCID(t *testing.T, srv *helpers.TestServer) string {
	t.Helper()
	resp := ec2Query(t, srv, "CreateVpc", url.Values{"CidrBlock": []string{"10.7.0.0/16"}})
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	var out struct {
		Vpc struct {
			VpcID string `xml:"vpcId"`
		} `xml:"vpc"`
	}
	if err := xml.Unmarshal(readBody(t, resp), &out); err != nil {
		t.Fatal(err)
	}
	return out.Vpc.VpcID
}

func TestDescribeVpcAttribute_emptyAttributeIsMissingParameter(t *testing.T) {
	srv := helpers.NewTestServer(t)
	vpcID := createVPCID(t, srv)

	resp := ec2Query(t, srv, "DescribeVpcAttribute", url.Values{"VpcId": []string{vpcID}})
	defer resp.Body.Close()
	assertEC2QueryError(t, resp, http.StatusBadRequest, "MissingParameter")

	resp = ec2Query(t, srv, "DescribeVpcAttribute", url.Values{"VpcId": []string{vpcID}, "Attribute": []string{"bogus"}})
	defer resp.Body.Close()
	assertEC2QueryError(t, resp, http.StatusBadRequest, "InvalidParameterValue")
}

func TestCreateSecurityGroup_duplicateNameInVPCIsRejected(t *testing.T) {
	srv := helpers.NewTestServer(t)
	vpcID := createVPCID(t, srv)

	for _, name := range []string{"default", "web"} {
		first := ec2Query(t, srv, "CreateSecurityGroup", url.Values{
			"GroupName": []string{name}, "GroupDescription": []string{"d"}, "VpcId": []string{vpcID},
		})
		if name == "default" {
			defer first.Body.Close()
			assertEC2QueryError(t, first, http.StatusBadRequest, "InvalidGroup.Duplicate")
			continue
		}
		helpers.AssertStatus(t, first, http.StatusOK)
		again := ec2Query(t, srv, "CreateSecurityGroup", url.Values{
			"GroupName": []string{name}, "GroupDescription": []string{"d"}, "VpcId": []string{vpcID},
		})
		defer again.Body.Close()
		assertEC2QueryError(t, again, http.StatusBadRequest, "InvalidGroup.Duplicate")
	}
}

func TestDescribeSecurityGroupRules_allProtocolsRuleHasNoPorts(t *testing.T) {
	srv := helpers.NewTestServer(t)
	vpcID := createVPCID(t, srv)

	resp := ec2Query(t, srv, "DescribeSecurityGroupRules", url.Values{
		"Filter.1.Name": []string{"group-id"}, "Filter.1.Value.1": []string{"sg-none"},
	})
	resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)

	d := ec2Query(t, srv, "DescribeSecurityGroups", url.Values{
		"Filter.1.Name": []string{"vpc-id"}, "Filter.1.Value.1": []string{vpcID},
	})
	defer d.Body.Close()
	var groups struct {
		IDs []string `xml:"securityGroupInfo>item>groupId"`
	}
	if err := xml.Unmarshal(readBody(t, d), &groups); err != nil || len(groups.IDs) == 0 {
		t.Fatalf("default group missing: %v %v", groups, err)
	}
	r := ec2Query(t, srv, "DescribeSecurityGroupRules", url.Values{
		"Filter.1.Name": []string{"group-id"}, "Filter.1.Value.1": []string{groups.IDs[0]},
	})
	defer r.Body.Close()
	body := string(readBody(t, r))
	if !strings.Contains(body, "<fromPort>-1</fromPort>") || !strings.Contains(body, "<toPort>-1</toPort>") {
		t.Errorf("all-protocols egress rule should report ports -1/-1, got: %s", body)
	}
}

func TestDescribeNetworkInterfaces_filtersByGroupID(t *testing.T) {
	srv := helpers.NewTestServer(t)
	vpcID := createVPCID(t, srv)
	sub := ec2Query(t, srv, "CreateSubnet", url.Values{"VpcId": []string{vpcID}, "CidrBlock": []string{"10.7.1.0/24"}})
	defer sub.Body.Close()
	helpers.AssertStatus(t, sub, http.StatusOK)
	var s struct {
		ID string `xml:"subnet>subnetId"`
	}
	if err := xml.Unmarshal(readBody(t, sub), &s); err != nil {
		t.Fatal(err)
	}
	eni := ec2Query(t, srv, "CreateNetworkInterface", url.Values{
		"SubnetId": []string{s.ID}, "SecurityGroupId.1": []string{"sg-aaaa1111"},
	})
	defer eni.Body.Close()
	helpers.AssertStatus(t, eni, http.StatusOK)

	count := func(group string) int {
		r := ec2Query(t, srv, "DescribeNetworkInterfaces", url.Values{
			"Filter.1.Name": []string{"group-id"}, "Filter.1.Value.1": []string{group},
		})
		defer r.Body.Close()
		helpers.AssertStatus(t, r, http.StatusOK)
		return strings.Count(string(readBody(t, r)), "<networkInterfaceId>")
	}
	if got := count("sg-aaaa1111"); got != 1 {
		t.Errorf("group-id match: got %d interfaces, want 1", got)
	}
	if got := count("sg-other"); got != 0 {
		t.Errorf("group-id miss: got %d interfaces, want 0", got)
	}
}

func TestDeleteVpc_removesItsDefaultGroupAndACL(t *testing.T) {
	srv := helpers.NewTestServer(t)
	vpcID := createVPCID(t, srv)
	del := ec2Query(t, srv, "DeleteVpc", url.Values{"VpcId": []string{vpcID}})
	del.Body.Close()
	helpers.AssertStatus(t, del, http.StatusOK)

	for action, marker := range map[string]string{"DescribeSecurityGroups": "<groupId>", "DescribeNetworkAcls": "<networkAclId>"} {
		r := ec2Query(t, srv, action, url.Values{"Filter.1.Name": []string{"vpc-id"}, "Filter.1.Value.1": []string{vpcID}})
		body := string(readBody(t, r))
		r.Body.Close()
		if strings.Contains(body, marker) {
			t.Errorf("%s still lists the deleted VPC's default: %s", action, body)
		}
	}
}

func TestAuthorizeSecurityGroupIngress_returnsTheRulesItCreated(t *testing.T) {
	srv := helpers.NewTestServer(t)
	vpcID := createVPCID(t, srv)
	cr := ec2Query(t, srv, "CreateSecurityGroup", url.Values{
		"GroupName": []string{"rules"}, "GroupDescription": []string{"d"}, "VpcId": []string{vpcID},
	})
	defer cr.Body.Close()
	var g struct {
		ID string `xml:"groupId"`
	}
	if err := xml.Unmarshal(readBody(t, cr), &g); err != nil {
		t.Fatal(err)
	}

	for _, action := range []string{"AuthorizeSecurityGroupIngress", "AuthorizeSecurityGroupEgress"} {
		resp := ec2Query(t, srv, action, url.Values{
			"GroupId":                           []string{g.ID},
			"IpPermissions.1.IpProtocol":        []string{"tcp"},
			"IpPermissions.1.FromPort":          []string{"5432"},
			"IpPermissions.1.ToPort":            []string{"5432"},
			"IpPermissions.1.IpRanges.1.CidrIp": []string{"10.9.0.0/16"},
		})
		var out struct {
			IDs []string `xml:"securityGroupRuleSet>item>securityGroupRuleId"`
		}
		err := xml.Unmarshal(readBody(t, resp), &out)
		resp.Body.Close()
		if err != nil || len(out.IDs) != 1 {
			t.Fatalf("%s: want one securityGroupRuleId, got %v (%v)", action, out.IDs, err)
		}
		d := ec2Query(t, srv, "DescribeSecurityGroupRules", url.Values{"SecurityGroupRuleId.1": []string{out.IDs[0]}})
		body := string(readBody(t, d))
		d.Body.Close()
		if !strings.Contains(body, out.IDs[0]) || !strings.Contains(body, "<fromPort>5432</fromPort>") {
			t.Errorf("%s: DescribeSecurityGroupRules does not read back %s: %s", action, out.IDs[0], body)
		}

		// The provider deletes the rule by id.
		revoke := strings.Replace(action, "Authorize", "Revoke", 1)
		rv := ec2Query(t, srv, revoke, url.Values{"GroupId": []string{g.ID}, "SecurityGroupRuleId.1": []string{out.IDs[0]}})
		helpers.AssertStatus(t, rv, http.StatusOK)
		rv.Body.Close()
		gone := ec2Query(t, srv, "DescribeSecurityGroupRules", url.Values{"SecurityGroupRuleId.1": []string{out.IDs[0]}})
		defer gone.Body.Close()
		assertEC2QueryError(t, gone, http.StatusBadRequest, "InvalidSecurityGroupRuleId.NotFound")
	}
}
