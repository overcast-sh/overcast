package ec2

// handler_securitygrouprules.go — DescribeSecurityGroupRules, the per-rule view
// of the rules a security group stores as permissions.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"net/http"

	"github.com/overcast-sh/overcast/internal/protocol"
)

type xmlDescribeSecurityGroupRulesResponse struct {
	XMLName          xml.Name               `xml:"DescribeSecurityGroupRulesResponse"`
	Xmlns            string                 `xml:"xmlns,attr"`
	RequestID        string                 `xml:"requestId"`
	SecurityGroupSet []xmlSecurityGroupRule `xml:"securityGroupRuleSet>item"`
}

type xmlSecurityGroupRule struct {
	SecurityGroupRuleID string   `xml:"securityGroupRuleId"`
	GroupID             string   `xml:"groupId"`
	GroupOwnerID        string   `xml:"groupOwnerId"`
	IsEgress            bool     `xml:"isEgress"`
	IPProtocol          string   `xml:"ipProtocol"`
	FromPort            int      `xml:"fromPort"`
	ToPort              int      `xml:"toPort"`
	CidrIPv4            string   `xml:"cidrIpv4"`
	Description         string   `xml:"description,omitempty"`
	TagSet              []xmlTag `xml:"tagSet>item,omitempty"`
}

// securityGroupRuleView is one CIDR of one permission of one group, which is
// what AWS calls a rule.
type securityGroupRuleView struct {
	id      string
	groupID string
	egress  bool
	perm    IpPermission
	cidr    IpRange
}

var securityGroupRuleFilters = declareFilters(filterSpec[*securityGroupRuleView]{
	op:     "DescribeSecurityGroupRules",
	tagged: true,
	attrs: map[string]filterAttr[*securityGroupRuleView]{
		"group-id":               attr(func(v *securityGroupRuleView) string { return v.groupID }),
		"security-group-rule-id": attr(func(v *securityGroupRuleView) string { return v.id }),
	},
})

// securityGroupRuleID derives a rule's id from what identifies it, so the same
// rule has the same id on every describe without the id being stored.
func securityGroupRuleID(groupID string, egress bool, p IpPermission, cidr string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%t|%s|%d|%d|%s", groupID, egress, p.IpProtocol, p.FromPort, p.ToPort, cidr)))
	return "sgr-" + hex.EncodeToString(sum[:])[:17]
}

// DescribeSecurityGroupRules lists security group rules, optionally filtered.
func (h *Handler) DescribeSecurityGroupRules(w http.ResponseWriter, r *http.Request) {
	resp, aerr := h.describeSecurityGroupRules(r.Context(), requestQuery(r, "SecurityGroupRuleId"))
	writeDescribe(w, r, resp, aerr)
}

func (h *Handler) describeSecurityGroupRules(ctx context.Context, q describeQuery) (*xmlDescribeSecurityGroupRulesResponse, *protocol.AWSError) {
	filters, aerr := securityGroupRuleFilters.parse(q.filters)
	if aerr != nil {
		return nil, aerr
	}
	groups, aerr := h.store.listSecurityGroups(ctx)
	if aerr != nil {
		return nil, aerr
	}
	var rules []*securityGroupRuleView
	for _, sg := range groups {
		for _, dir := range []struct {
			egress bool
			perms  []IpPermission
		}{{false, sg.IpPermissions}, {true, sg.IpPermissionsEgress}} {
			for _, p := range dir.perms {
				for _, c := range p.IpRanges {
					rules = append(rules, &securityGroupRuleView{
						id:      securityGroupRuleID(sg.GroupID, dir.egress, p, c.CidrIp),
						groupID: sg.GroupID,
						egress:  dir.egress,
						perm:    p,
						cidr:    c,
					})
				}
			}
		}
	}
	for _, id := range q.ids.all() {
		found := false
		for _, rule := range rules {
			found = found || rule.id == id
		}
		if !found {
			return nil, ec2err("InvalidSecurityGroupRuleId.NotFound",
				fmt.Sprintf("The security group rule ID '%s' does not exist", id), http.StatusBadRequest)
		}
	}
	tagsView, aerr := h.tagViewFor(ctx, q.filters, true)
	if aerr != nil {
		return nil, aerr
	}
	items := make([]xmlSecurityGroupRule, 0, len(rules))
	for _, rule := range rules {
		if !q.ids.has(rule.id) || !filters.matches(rule) {
			continue
		}
		tags, ok := tagsView.keep(rule.id)
		if !ok {
			continue
		}
		item := h.ruleXML(rule)
		item.TagSet = xmlTagsOf(tags)
		items = append(items, item)
	}
	return &xmlDescribeSecurityGroupRulesResponse{
		Xmlns:            ec2XMLNS,
		RequestID:        protocol.RequestIDFromContext(ctx),
		SecurityGroupSet: items,
	}, nil
}

// ruleXML renders one rule the way DescribeSecurityGroupRules does, without tags.
func (h *Handler) ruleXML(rule *securityGroupRuleView) xmlSecurityGroupRule {
	from, to := rule.perm.FromPort, rule.perm.ToPort
	if rule.perm.IpProtocol == "-1" {
		// An all-protocols rule has no ports; AWS reports both as -1.
		from, to = -1, -1
	}
	return xmlSecurityGroupRule{
		SecurityGroupRuleID: rule.id,
		GroupID:             rule.groupID,
		GroupOwnerID:        h.cfg.AccountID,
		IsEgress:            rule.egress,
		IPProtocol:          rule.perm.IpProtocol,
		FromPort:            from,
		ToPort:              to,
		CidrIPv4:            rule.cidr.CidrIp,
		Description:         rule.cidr.Description,
	}
}

// authorizedRules returns the rules a just-authorized set of permissions
// created, one per CIDR, with the same ids DescribeSecurityGroupRules derives.
// The Terraform provider reads them from the Authorize response to find the
// rule it made.
func (h *Handler) authorizedRules(groupID string, egress bool, perms []IpPermission) []xmlSecurityGroupRule {
	var out []xmlSecurityGroupRule
	for _, p := range perms {
		for _, c := range p.IpRanges {
			out = append(out, h.ruleXML(&securityGroupRuleView{
				id: securityGroupRuleID(groupID, egress, p, c.CidrIp), groupID: groupID, egress: egress, perm: p, cidr: c,
			}))
		}
	}
	return out
}

// revokeRules removes what a Revoke call names from the group's ingress or
// egress side. The call names either permissions or rule ids, as on AWS; the
// Terraform provider revokes by id. A rule is one CIDR of a permission, so
// removing it leaves the permission's other CIDRs in place.
func revokeRules(sg *SecurityGroup, egress bool, perms []IpPermission, ruleIDs []string) *protocol.AWSError {
	side := &sg.IpPermissions
	if egress {
		side = &sg.IpPermissionsEgress
	}
	if len(perms) == 0 && len(ruleIDs) == 0 {
		return ec2err("MissingParameter", "IpPermissions are required", http.StatusBadRequest)
	}
	for _, revoke := range perms {
		if !removePermission(side, revoke) {
			return ec2err("InvalidPermission.NotFound", "The specified rule does not exist in this security group", http.StatusBadRequest)
		}
	}
	for _, id := range ruleIDs {
		if !removeRuleByID(side, sg.GroupID, egress, id) {
			return ec2err("InvalidSecurityGroupRuleId.NotFound",
				fmt.Sprintf("The security group rule ID '%s' does not exist", id), http.StatusBadRequest)
		}
	}
	return nil
}

func removeRuleByID(perms *[]IpPermission, groupID string, egress bool, id string) bool {
	for i, p := range *perms {
		for j, c := range p.IpRanges {
			if securityGroupRuleID(groupID, egress, p, c.CidrIp) != id {
				continue
			}
			ranges := append(append([]IpRange{}, p.IpRanges[:j]...), p.IpRanges[j+1:]...)
			if len(ranges) == 0 {
				*perms = append((*perms)[:i], (*perms)[i+1:]...)
			} else {
				(*perms)[i].IpRanges = ranges
			}
			return true
		}
	}
	return false
}
