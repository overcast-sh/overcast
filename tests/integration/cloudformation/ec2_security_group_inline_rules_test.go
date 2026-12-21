package cloudformation_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/overcast-sh/overcast/tests/helpers"
)

// TestCreateStack_ec2SecurityGroupInlineRulesRepeatingDefaults covers the
// template CDK emits for allowAllOutbound: an inline SecurityGroupEgress rule
// identical to the egress rule every new group already has. Real
// CloudFormation replaces the default rule with the template's, so the stack
// must reach CREATE_COMPLETE even though AuthorizeSecurityGroupEgress answers
// InvalidPermission.Duplicate for a rule already in the group.
func TestCreateStack_ec2SecurityGroupInlineRulesRepeatingDefaults(t *testing.T) {
	// Given: a group whose inline egress repeats the default and whose two
	// inline ingress entries are identical
	srv := helpers.NewTestServer(t)
	template := `{
  "AWSTemplateFormatVersion": "2010-09-09",
  "Resources": {
    "AppSG": {
      "Type": "AWS::EC2::SecurityGroup",
      "Properties": {
        "GroupDescription": "app sg",
        "SecurityGroupEgress": [
          {"CidrIp": "0.0.0.0/0", "Description": "Allow all outbound traffic by default", "IpProtocol": "-1"}
        ],
        "SecurityGroupIngress": [
          {"CidrIp": "10.0.0.0/8", "IpProtocol": "tcp", "FromPort": 22, "ToPort": 22},
          {"CidrIp": "10.0.0.0/8", "IpProtocol": "tcp", "FromPort": 22, "ToPort": 22}
        ]
      }
    }
  }
}`

	// When: the stack is created
	create := cfnQuery(t, srv, "CreateStack", url.Values{
		"StackName":    []string{"ec2-sg-inline-rules"},
		"TemplateBody": []string{template},
	})
	defer create.Body.Close()
	helpers.AssertStatus(t, create, http.StatusOK)

	// Then: it completes, and the group holds exactly one egress rule
	waitForStackStatus(t, srv, "ec2-sg-inline-rules", "CREATE_COMPLETE")
	sgID := listedStackResourcePhysicalID(t, srv, "ec2-sg-inline-rules", "AppSG")
	describe := ec2Query(t, srv, "DescribeSecurityGroups", url.Values{"GroupId.1": []string{sgID}})
	body := string(readBody(t, describe))
	describe.Body.Close()
	helpers.AssertStatus(t, describe, http.StatusOK)
	if n := strings.Count(body, "<ipProtocol>-1</ipProtocol>"); n != 1 {
		t.Errorf("egress rules with protocol -1 = %d, want 1: %s", n, body)
	}
}
