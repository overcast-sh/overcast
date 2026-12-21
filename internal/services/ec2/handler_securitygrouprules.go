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
	SecurityGroupRuleID string                  `xml:"securityGroupRuleId"`
	GroupID             string                  `xml:"groupId"`
	GroupOwnerID        string                  `xml:"groupOwnerId"`
	IsEgress            bool                    `xml:"isEgress"`
	IPProtocol          string                  `xml:"ipProtocol"`
	FromPort            int                     `xml:"fromPort"`
	ToPort              int                     `xml:"toPort"`
	CidrIPv4            string                  `xml:"cidrIpv4,omitempty"`
	ReferencedGroupInfo *xmlReferencedGroupInfo `xml:"referencedGroupInfo,omitempty"`
	Description         string                  `xml:"description,omitempty"`
	TagSet              []xmlTag                `xml:"tagSet>item,omitempty"`
}

type xmlReferencedGroupInfo struct {
	GroupID string `xml:"groupId"`
	UserID  string `xml:"userId,omitempty"`
}

// ruleSource is where a rule's traffic comes from or goes to: a CIDR range or
// a security group. Exactly one of the two is set.
type ruleSource struct {
	cidr IpRange
	pair UserIdGroupPair
}

// key identifies the source within a permission, so two rules with the same
// protocol, ports and source are the same rule.
func (s ruleSource) key() string {
	if s.pair.GroupId != "" {
		return "sg:" + s.pair.GroupId
	}
	return s.cidr.CidrIp
}

func (s ruleSource) description() string {
	if s.pair.GroupId != "" {
		return s.pair.Description
	}
	return s.cidr.Description
}

// peer renders the source the way AWS names it in InvalidPermission.Duplicate.
func (s ruleSource) peer() string {
	if s.pair.GroupId != "" {
		return s.pair.GroupId
	}
	return s.cidr.CidrIp
}

// ruleSources lists the sources of one permission: each CIDR, then each group.
func ruleSources(p IpPermission) []ruleSource {
	out := make([]ruleSource, 0, len(p.IpRanges)+len(p.UserIdGroupPairs))
	for _, c := range p.IpRanges {
		out = append(out, ruleSource{cidr: c})
	}
	for _, g := range p.UserIdGroupPairs {
		out = append(out, ruleSource{pair: g})
	}
	return out
}

// securityGroupRuleView is one source of one permission of one group, which is
// what AWS calls a rule.
type securityGroupRuleView struct {
	id      string
	groupID string
	egress  bool
	perm    IpPermission
	source  ruleSource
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
func securityGroupRuleID(groupID string, egress bool, p IpPermission, source ruleSource) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%t|%s|%d|%d|%s", groupID, egress, p.IpProtocol, p.FromPort, p.ToPort, source.key())))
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
				for _, src := range ruleSources(p) {
					rules = append(rules, &securityGroupRuleView{
						id:      securityGroupRuleID(sg.GroupID, dir.egress, p, src),
						groupID: sg.GroupID,
						egress:  dir.egress,
						perm:    p,
						source:  src,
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
	out := xmlSecurityGroupRule{
		SecurityGroupRuleID: rule.id,
		GroupID:             rule.groupID,
		GroupOwnerID:        h.cfg.AccountID,
		IsEgress:            rule.egress,
		IPProtocol:          rule.perm.IpProtocol,
		FromPort:            from,
		ToPort:              to,
		CidrIPv4:            rule.source.cidr.CidrIp,
		Description:         rule.source.description(),
	}
	if g := rule.source.pair; g.GroupId != "" {
		out.ReferencedGroupInfo = &xmlReferencedGroupInfo{GroupID: g.GroupId, UserID: g.UserId}
	}
	return out
}

// authorizedRules returns the rules a just-authorized set of permissions
// created, one per CIDR or group, with the same ids DescribeSecurityGroupRules derives.
// The Terraform provider reads them from the Authorize response to find the
// rule it made.
func (h *Handler) authorizedRules(groupID string, egress bool, perms []IpPermission) []xmlSecurityGroupRule {
	var out []xmlSecurityGroupRule
	for _, p := range perms {
		for _, src := range ruleSources(p) {
			out = append(out, h.ruleXML(&securityGroupRuleView{
				id: securityGroupRuleID(groupID, egress, p, src), groupID: groupID, egress: egress, perm: p, source: src,
			}))
		}
	}
	return out
}

// revokeRules removes what a Revoke call names from the group's ingress or
// egress side. The call names either permissions or rule ids, as on AWS; the
// Terraform provider revokes by id. A rule is one CIDR or group of a
// permission, so removing it leaves the permission's other sources in place.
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
		for _, src := range ruleSources(p) {
			if securityGroupRuleID(groupID, egress, p, src) != id {
				continue
			}
			if src.pair.GroupId != "" {
				(*perms)[i].UserIdGroupPairs = withoutGroup(p.UserIdGroupPairs, src.pair.GroupId)
			} else {
				(*perms)[i].IpRanges = withoutCIDR(p.IpRanges, src.cidr.CidrIp)
			}
			if len((*perms)[i].IpRanges) == 0 && len((*perms)[i].UserIdGroupPairs) == 0 {
				*perms = append((*perms)[:i], (*perms)[i+1:]...)
			}
			return true
		}
	}
	return false
}

func withoutCIDR(ranges []IpRange, cidr string) []IpRange {
	out := make([]IpRange, 0, len(ranges))
	for _, r := range ranges {
		if r.CidrIp != cidr {
			out = append(out, r)
		}
	}
	return out
}

func withoutGroup(pairs []UserIdGroupPair, groupID string) []UserIdGroupPair {
	out := make([]UserIdGroupPair, 0, len(pairs))
	for _, g := range pairs {
		if g.GroupId != groupID {
			out = append(out, g)
		}
	}
	return out
}

// authorizePermissions adds permissions to one side of a group and returns
// them as stored, with the owning account filled in on each group source.
//
// AWS refuses the whole call with InvalidPermission.Duplicate when any rule it
// names is already in the group, or is named twice in the call:
// https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_AuthorizeSecurityGroupIngress.html
func (h *Handler) authorizePermissions(ctx context.Context, groupID string, egress bool, perms []IpPermission) ([]IpPermission, *protocol.AWSError) {
	sg, aerr := h.store.getSecurityGroup(ctx, groupID)
	if aerr != nil {
		return nil, aerr
	}
	side := &sg.IpPermissions
	if egress {
		side = &sg.IpPermissionsEgress
	}

	stored := make([]IpPermission, len(perms))
	for i, p := range perms {
		stored[i] = p
		stored[i].UserIdGroupPairs = nil
		for _, g := range p.UserIdGroupPairs {
			if g.UserId == "" {
				g.UserId = h.cfg.AccountID
			}
			stored[i].UserIdGroupPairs = append(stored[i].UserIdGroupPairs, g)
		}
	}

	type ruleKey struct {
		protocol string
		from, to int
		source   string
	}
	seen := make(map[ruleKey]bool)
	for _, p := range *side {
		for _, src := range ruleSources(p) {
			seen[ruleKey{p.IpProtocol, p.FromPort, p.ToPort, src.key()}] = true
		}
	}
	for _, p := range stored {
		for _, src := range ruleSources(p) {
			k := ruleKey{p.IpProtocol, p.FromPort, p.ToPort, src.key()}
			if seen[k] {
				return nil, ec2err("InvalidPermission.Duplicate",
					fmt.Sprintf("the specified rule \"peer: %s, %s, from port: %d, to port: %d, ALLOW\" already exists",
						src.peer(), p.IpProtocol, p.FromPort, p.ToPort),
					http.StatusBadRequest)
			}
			seen[k] = true
		}
	}

	*side = append(*side, stored...)
	if aerr := h.store.putSecurityGroup(ctx, sg); aerr != nil {
		return nil, aerr
	}
	return stored, nil
}
