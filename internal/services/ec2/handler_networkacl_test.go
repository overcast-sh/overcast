package ec2

import (
	"encoding/xml"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// The AWS Terraform provider reads a VPC's default network ACL, main route
// table and default security group after CreateVpc and fails aws_vpc when one
// is absent (#2355).
func TestCreateVpc_createsTheDefaultNetworkAclAndSecurityGroup(t *testing.T) {
	h := defaultVPCHandler(t)
	create := invokeTyped(t, h, "CreateVpc", url.Values{"CidrBlock": {"10.20.0.0/16"}})
	var created struct {
		Vpc struct {
			VpcID string `xml:"vpcId"`
		} `xml:"vpc"`
	}
	if err := xml.Unmarshal(create.Body.Bytes(), &created); err != nil || created.Vpc.VpcID == "" {
		t.Fatalf("CreateVpc = %d %s", create.Code, create.Body.String())
	}
	vpcID := created.Vpc.VpcID
	sub := invokeTyped(t, h, "CreateSubnet", url.Values{"VpcId": {vpcID}, "CidrBlock": {"10.20.1.0/24"}})
	if sub.Code != http.StatusOK {
		t.Fatalf("CreateSubnet = %d %s", sub.Code, sub.Body.String())
	}

	filters := url.Values{}
	filters.Set("Filter.1.Name", "vpc-id")
	filters.Set("Filter.1.Value.1", vpcID)
	filters.Set("Filter.2.Name", "default")
	filters.Set("Filter.2.Value.1", "true")
	acls := invokeTyped(t, h, "DescribeNetworkAcls", filters)
	var got struct {
		Items []struct {
			ID      string `xml:"networkAclId"`
			VpcID   string `xml:"vpcId"`
			Default bool   `xml:"default"`
			Entries []struct {
				Rule   int    `xml:"ruleNumber"`
				Action string `xml:"ruleAction"`
				Egress bool   `xml:"egress"`
			} `xml:"entrySet>item"`
			Associations []struct {
				Subnet string `xml:"subnetId"`
			} `xml:"associationSet>item"`
		} `xml:"networkAclSet>item"`
	}
	if err := xml.Unmarshal(acls.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v: %s", err, acls.Body.String())
	}
	if len(got.Items) != 1 || !got.Items[0].Default || got.Items[0].VpcID != vpcID {
		t.Fatalf("want one default ACL for %s, got %s", vpcID, acls.Body.String())
	}
	if n := len(got.Items[0].Entries); n != 4 {
		t.Fatalf("entries = %d, want allow and deny in each direction: %s", n, acls.Body.String())
	}
	if len(got.Items[0].Associations) != 1 {
		t.Fatalf("associations = %d, want the one subnet: %s", len(got.Items[0].Associations), acls.Body.String())
	}

	sgs := invokeTyped(t, h, "DescribeSecurityGroups", url.Values{
		"Filter.1.Name": {"vpc-id"}, "Filter.1.Value.1": {vpcID},
		"Filter.2.Name": {"group-name"}, "Filter.2.Value.1": {"default"},
	})
	if !strings.Contains(sgs.Body.String(), "<groupName>default</groupName>") {
		t.Fatalf("no default security group for the VPC: %s", sgs.Body.String())
	}

	// Nothing is left behind once the VPC is gone.
	if d := invokeTyped(t, h, "DeleteSubnet", url.Values{"SubnetId": {strings.Split(strings.Split(sub.Body.String(), "<subnetId>")[1], "</subnetId>")[0]}}); d.Code != http.StatusOK {
		t.Fatalf("DeleteSubnet = %d %s", d.Code, d.Body.String())
	}
	if d := invokeTyped(t, h, "DeleteVpc", url.Values{"VpcId": {vpcID}}); d.Code != http.StatusOK {
		t.Fatalf("DeleteVpc = %d %s", d.Code, d.Body.String())
	}
	after := invokeTyped(t, h, "DescribeNetworkAcls", filters)
	if strings.Contains(after.Body.String(), vpcID) {
		t.Fatalf("default ACL outlived its VPC: %s", after.Body.String())
	}
	sgAfter := invokeTyped(t, h, "DescribeSecurityGroups", url.Values{"Filter.1.Name": {"vpc-id"}, "Filter.1.Value.1": {vpcID}})
	if strings.Contains(sgAfter.Body.String(), vpcID) {
		t.Fatalf("default security group outlived its VPC: %s", sgAfter.Body.String())
	}
}

func TestDescribeSecurityGroupRules_listsOneRulePerCidr(t *testing.T) {
	h := defaultVPCHandler(t)
	ctx := t.Context()
	if aerr := h.store.putSecurityGroup(ctx, &SecurityGroup{
		GroupID: "sg-00000001", GroupName: "web", VpcID: "vpc-1",
		IpPermissions: []IpPermission{{IpProtocol: "tcp", FromPort: 443, ToPort: 443,
			IpRanges: []IpRange{{CidrIp: "10.0.0.0/8", Description: "internal"}, {CidrIp: "192.168.0.0/16"}}}},
		IpPermissionsEgress: []IpPermission{{IpProtocol: "-1", IpRanges: []IpRange{{CidrIp: "0.0.0.0/0"}}}},
	}); aerr != nil {
		t.Fatal(aerr.Message)
	}
	q := typedQuery(nil, []ec2Filter{{Name: "group-id", Values: []string{"sg-00000001"}}})
	first, aerr := h.describeSecurityGroupRules(ctx, q)
	if aerr != nil {
		t.Fatal(aerr.Message)
	}
	if len(first.SecurityGroupSet) != 3 {
		t.Fatalf("rules = %d, want 3", len(first.SecurityGroupSet))
	}
	second, _ := h.describeSecurityGroupRules(ctx, q)
	if first.SecurityGroupSet[0].SecurityGroupRuleID != second.SecurityGroupSet[0].SecurityGroupRuleID {
		t.Fatal("a rule's id changed between describes")
	}
	byID, aerr := h.describeSecurityGroupRules(ctx, typedQuery([]string{first.SecurityGroupSet[1].SecurityGroupRuleID}, nil))
	if aerr != nil || len(byID.SecurityGroupSet) != 1 {
		t.Fatalf("by id = %v %v", byID, aerr)
	}
	if _, aerr := h.describeSecurityGroupRules(ctx, typedQuery([]string{"sgr-0123456789abcdef0"}, nil)); aerr == nil || aerr.Code != "InvalidSecurityGroupRuleId.NotFound" {
		t.Fatalf("unknown id error = %v", aerr)
	}
}
