package ec2_test

import (
	"encoding/xml"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/overcast-sh/overcast/tests/helpers"
)

// A rule whose source is another security group (#2377). DescribeSecurityGroups
// lists it under groups (the SDK's UserIdGroupPairs) with the source's group id
// and owner, and authorizing the same rule twice fails with
// InvalidPermission.Duplicate. Without both, Terraform's aws_security_group
// plans the rule again after every apply and the next apply adds a copy.
// https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_IpPermission.html
// https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_AuthorizeSecurityGroupIngress.html

func createSecurityGroupID(t *testing.T, srv *helpers.TestServer, vpcID, name string) string {
	t.Helper()
	resp := ec2Query(t, srv, "CreateSecurityGroup", url.Values{
		"GroupName": []string{name}, "GroupDescription": []string{"d"}, "VpcId": []string{vpcID},
	})
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	var g struct {
		ID string `xml:"groupId"`
	}
	if err := xml.Unmarshal(readBody(t, resp), &g); err != nil {
		t.Fatal(err)
	}
	return g.ID
}

func groupSourcedRule(dst, src string) url.Values {
	return url.Values{
		"GroupId":                          []string{dst},
		"IpPermissions.1.IpProtocol":       []string{"tcp"},
		"IpPermissions.1.FromPort":         []string{"5432"},
		"IpPermissions.1.ToPort":           []string{"5432"},
		"IpPermissions.1.Groups.1.GroupId": []string{src},
		"IpPermissions.1.Groups.1.UserId":  []string{"000000000000"},
	}
}

func TestDescribeSecurityGroups_listsGroupSourcedRules(t *testing.T) {
	srv := helpers.NewTestServer(t)
	vpcID := createVPCID(t, srv)
	app := createSecurityGroupID(t, srv, vpcID, "app")
	db := createSecurityGroupID(t, srv, vpcID, "db")

	auth := ec2Query(t, srv, "AuthorizeSecurityGroupIngress", groupSourcedRule(db, app))
	helpers.AssertStatus(t, auth, http.StatusOK)
	var ruleOut struct {
		Rules []struct {
			ID         string `xml:"securityGroupRuleId"`
			Referenced string `xml:"referencedGroupInfo>groupId"`
			Cidr       string `xml:"cidrIpv4"`
		} `xml:"securityGroupRuleSet>item"`
	}
	if err := xml.Unmarshal(readBody(t, auth), &ruleOut); err != nil {
		t.Fatal(err)
	}
	auth.Body.Close()
	if len(ruleOut.Rules) != 1 || ruleOut.Rules[0].Referenced != app || ruleOut.Rules[0].Cidr != "" {
		t.Fatalf("Authorize rule set = %+v, want one rule referencing %s and no CIDR", ruleOut.Rules, app)
	}

	d := ec2Query(t, srv, "DescribeSecurityGroups", url.Values{"GroupId.1": []string{db}})
	defer d.Body.Close()
	var out struct {
		Pairs []struct {
			GroupID string `xml:"groupId"`
			UserID  string `xml:"userId"`
		} `xml:"securityGroupInfo>item>ipPermissions>item>groups>item"`
	}
	if err := xml.Unmarshal(readBody(t, d), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Pairs) != 1 || out.Pairs[0].GroupID != app || out.Pairs[0].UserID == "" {
		t.Fatalf("groups = %+v, want one pair for %s with a UserId", out.Pairs, app)
	}

	// The rule is readable by id and revocable by id, as the provider does.
	r := ec2Query(t, srv, "DescribeSecurityGroupRules", url.Values{"SecurityGroupRuleId.1": []string{ruleOut.Rules[0].ID}})
	body := string(readBody(t, r))
	r.Body.Close()
	if !strings.Contains(body, "<referencedGroupInfo>") || !strings.Contains(body, app) {
		t.Errorf("DescribeSecurityGroupRules does not show the referenced group: %s", body)
	}
	rv := ec2Query(t, srv, "RevokeSecurityGroupIngress", url.Values{"GroupId": []string{db}, "SecurityGroupRuleId.1": []string{ruleOut.Rules[0].ID}})
	helpers.AssertStatus(t, rv, http.StatusOK)
	rv.Body.Close()
}

func TestAuthorizeSecurityGroupIngress_identicalRuleIsDuplicate(t *testing.T) {
	srv := helpers.NewTestServer(t)
	vpcID := createVPCID(t, srv)
	app := createSecurityGroupID(t, srv, vpcID, "app")
	db := createSecurityGroupID(t, srv, vpcID, "db")

	for name, params := range map[string]url.Values{
		"group-sourced": groupSourcedRule(db, app),
		"CIDR-sourced": {
			"GroupId":                           []string{db},
			"IpPermissions.1.IpProtocol":        []string{"tcp"},
			"IpPermissions.1.FromPort":          []string{"443"},
			"IpPermissions.1.ToPort":            []string{"443"},
			"IpPermissions.1.IpRanges.1.CidrIp": []string{"10.0.0.0/8"},
		},
	} {
		first := ec2Query(t, srv, "AuthorizeSecurityGroupIngress", params)
		helpers.AssertStatus(t, first, http.StatusOK)
		first.Body.Close()

		again := ec2Query(t, srv, "AuthorizeSecurityGroupIngress", params)
		defer again.Body.Close()
		if again.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: second authorize = %d, want 400", name, again.StatusCode)
			continue
		}
		assertEC2QueryError(t, again, http.StatusBadRequest, "InvalidPermission.Duplicate")
	}

	// Nothing was stored twice.
	d := ec2Query(t, srv, "DescribeSecurityGroups", url.Values{"GroupId.1": []string{db}})
	defer d.Body.Close()
	if n := strings.Count(string(readBody(t, d)), "<ipProtocol>tcp</ipProtocol>"); n != 2 {
		t.Errorf("ingress permissions listed = %d, want 2", n)
	}
}

func TestRevokeSecurityGroupIngress_removesAGroupSourcedRuleByPermission(t *testing.T) {
	srv := helpers.NewTestServer(t)
	vpcID := createVPCID(t, srv)
	app := createSecurityGroupID(t, srv, vpcID, "app")
	other := createSecurityGroupID(t, srv, vpcID, "other")
	db := createSecurityGroupID(t, srv, vpcID, "db")
	for _, src := range []string{app, other} {
		resp := ec2Query(t, srv, "AuthorizeSecurityGroupIngress", groupSourcedRule(db, src))
		helpers.AssertStatus(t, resp, http.StatusOK)
		resp.Body.Close()
	}

	// Revoking the rule for one source leaves the other source's rule alone.
	rv := ec2Query(t, srv, "RevokeSecurityGroupIngress", groupSourcedRule(db, app))
	helpers.AssertStatus(t, rv, http.StatusOK)
	rv.Body.Close()

	d := ec2Query(t, srv, "DescribeSecurityGroups", url.Values{"GroupId.1": []string{db}})
	defer d.Body.Close()
	body := string(readBody(t, d))
	if strings.Contains(body, "<groupId>"+app+"</groupId>") || !strings.Contains(body, "<groupId>"+other+"</groupId>") {
		t.Errorf("after revoking %s, groups listed are wrong: %s", app, body)
	}
}

func TestDeleteSecurityGroup_referencedByAnotherGroupsRuleIsADependencyViolation(t *testing.T) {
	srv := helpers.NewTestServer(t)
	vpcID := createVPCID(t, srv)
	app := createSecurityGroupID(t, srv, vpcID, "app")
	db := createSecurityGroupID(t, srv, vpcID, "db")
	resp := ec2Query(t, srv, "AuthorizeSecurityGroupIngress", groupSourcedRule(db, app))
	helpers.AssertStatus(t, resp, http.StatusOK)
	resp.Body.Close()

	// The source group cannot go while a rule names it
	blocked := ec2Query(t, srv, "DeleteSecurityGroup", url.Values{"GroupId": []string{app}})
	defer blocked.Body.Close()
	assertEC2QueryError(t, blocked, http.StatusBadRequest, "DependencyViolation")

	// and can once the rule is revoked
	rv := ec2Query(t, srv, "RevokeSecurityGroupIngress", groupSourcedRule(db, app))
	helpers.AssertStatus(t, rv, http.StatusOK)
	rv.Body.Close()
	ok := ec2Query(t, srv, "DeleteSecurityGroup", url.Values{"GroupId": []string{app}})
	defer ok.Body.Close()
	helpers.AssertStatus(t, ok, http.StatusOK)
}
