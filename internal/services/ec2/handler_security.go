package ec2

import (
	"context"
	"encoding/xml"
	"net/http"
	"strconv"

	"github.com/overcast-sh/overcast/internal/protocol"
)

// ── XML response types ───────────────────────────────────────────────────────

type xmlAuthorizeSGIngressResponse struct {
	XMLName   xml.Name               `xml:"AuthorizeSecurityGroupIngressResponse"`
	Xmlns     string                 `xml:"xmlns,attr"`
	RequestID string                 `xml:"requestId"`
	Return    bool                   `xml:"return"`
	RuleSet   []xmlSecurityGroupRule `xml:"securityGroupRuleSet>item,omitempty"`
}

type xmlAuthorizeSGEgressResponse struct {
	XMLName   xml.Name               `xml:"AuthorizeSecurityGroupEgressResponse"`
	Xmlns     string                 `xml:"xmlns,attr"`
	RequestID string                 `xml:"requestId"`
	Return    bool                   `xml:"return"`
	RuleSet   []xmlSecurityGroupRule `xml:"securityGroupRuleSet>item,omitempty"`
}

type xmlRevokeSGIngressResponse struct {
	XMLName   xml.Name `xml:"RevokeSecurityGroupIngressResponse"`
	Xmlns     string   `xml:"xmlns,attr"`
	RequestID string   `xml:"requestId"`
	Return    bool     `xml:"return"`
}

type xmlRevokeSGEgressResponse struct {
	XMLName   xml.Name `xml:"RevokeSecurityGroupEgressResponse"`
	Xmlns     string   `xml:"xmlns,attr"`
	RequestID string   `xml:"requestId"`
	Return    bool     `xml:"return"`
}

type xmlDescribeSecurityGroupsResponse struct {
	XMLName   xml.Name           `xml:"DescribeSecurityGroupsResponse"`
	Xmlns     string             `xml:"xmlns,attr"`
	RequestID string             `xml:"requestId"`
	Groups    []xmlSecurityGroup `xml:"securityGroupInfo>item"`
}

type xmlSecurityGroup struct {
	OwnerID             string            `xml:"ownerId"`
	GroupID             string            `xml:"groupId"`
	GroupName           string            `xml:"groupName"`
	GroupDescription    string            `xml:"groupDescription"`
	VpcID               string            `xml:"vpcId"`
	IpPermissions       []xmlIpPermission `xml:"ipPermissions>item,omitempty"`
	IpPermissionsEgress []xmlIpPermission `xml:"ipPermissionsEgress>item,omitempty"`
	TagSet              []xmlTag          `xml:"tagSet>item,omitempty"`
}

type xmlIpPermission struct {
	IpProtocol string       `xml:"ipProtocol"`
	FromPort   int          `xml:"fromPort"`
	ToPort     int          `xml:"toPort"`
	Groups     *xmlGroupSet `xml:"groups,omitempty"`
	IpRanges   []xmlIpRange `xml:"ipRanges>item,omitempty"`
}

// xmlGroupSet is a pointer in xmlIpPermission so a permission with no group
// source writes no groups element at all.
type xmlGroupSet struct {
	Items []xmlUserIdGroupPair `xml:"item"`
}

type xmlUserIdGroupPair struct {
	GroupId     string `xml:"groupId"`
	UserId      string `xml:"userId,omitempty"`
	Description string `xml:"description,omitempty"`
}

type xmlIpRange struct {
	CidrIp      string `xml:"cidrIp"`
	Description string `xml:"description,omitempty"`
}

type xmlDescribeSubnetsResponse struct {
	XMLName   xml.Name    `xml:"DescribeSubnetsResponse"`
	Xmlns     string      `xml:"xmlns,attr"`
	RequestID string      `xml:"requestId"`
	Subnets   []xmlSubnet `xml:"subnetSet>item"`
}

// ── parseIpPermissions ───────────────────────────────────────────────────────

// parseIpPermissions parses IpPermissions.N.* form params.
func parseIpPermissions(r *http.Request) []IpPermission {
	var perms []IpPermission
	for i := 1; ; i++ {
		idx := strconv.Itoa(i)
		proto := r.FormValue("IpPermissions." + idx + ".IpProtocol")
		if proto == "" {
			break
		}
		fromPort := formInt(r, "IpPermissions."+idx+".FromPort", 0)
		toPort := formInt(r, "IpPermissions."+idx+".ToPort", 0)

		var ranges []IpRange
		for j := 1; ; j++ {
			cidr := r.FormValue("IpPermissions." + idx + ".IpRanges." + strconv.Itoa(j) + ".CidrIp")
			if cidr == "" {
				break
			}
			desc := r.FormValue("IpPermissions." + idx + ".IpRanges." + strconv.Itoa(j) + ".Description")
			ranges = append(ranges, IpRange{CidrIp: cidr, Description: desc})
		}

		var pairs []UserIdGroupPair
		for j := 1; ; j++ {
			prefix := "IpPermissions." + idx + ".Groups." + strconv.Itoa(j) + "."
			groupID := r.FormValue(prefix + "GroupId")
			if groupID == "" {
				break
			}
			pairs = append(pairs, UserIdGroupPair{
				GroupId:     groupID,
				UserId:      r.FormValue(prefix + "UserId"),
				Description: r.FormValue(prefix + "Description"),
			})
		}

		perms = append(perms, IpPermission{
			IpProtocol:       proto,
			FromPort:         fromPort,
			ToPort:           toPort,
			IpRanges:         ranges,
			UserIdGroupPairs: pairs,
		})
	}
	return perms
}

// ── AuthorizeSecurityGroupIngress ────────────────────────────────────────────

// AuthorizeSecurityGroupIngress adds inbound rules to a security group.
func (h *Handler) AuthorizeSecurityGroupIngress(w http.ResponseWriter, r *http.Request) {
	groupID := r.FormValue("GroupId")
	if groupID == "" {
		protocol.WriteEC2QueryXMLError(w, r, &protocol.AWSError{
			Code:       "MissingParameter",
			Message:    "GroupId is required",
			HTTPStatus: http.StatusBadRequest,
		})
		return
	}
	perms := parseIpPermissions(r)
	if len(perms) == 0 {
		protocol.WriteEC2QueryXMLError(w, r, &protocol.AWSError{
			Code:       "MissingParameter",
			Message:    "IpPermissions are required",
			HTTPStatus: http.StatusBadRequest,
		})
		return
	}

	perms, aerr := h.authorizePermissions(r.Context(), groupID, false, perms)
	if aerr != nil {
		protocol.WriteEC2QueryXMLError(w, r, aerr)
		return
	}

	protocol.WriteQueryXML(w, r, http.StatusOK, &xmlAuthorizeSGIngressResponse{
		Xmlns:     ec2XMLNS,
		RequestID: protocol.RequestIDFromContext(r.Context()),
		Return:    true,
		RuleSet:   h.authorizedRules(groupID, false, perms),
	})
}

// ── AuthorizeSecurityGroupEgress ─────────────────────────────────────────────

// AuthorizeSecurityGroupEgress adds outbound rules to a security group.
func (h *Handler) AuthorizeSecurityGroupEgress(w http.ResponseWriter, r *http.Request) {
	groupID := r.FormValue("GroupId")
	if groupID == "" {
		protocol.WriteEC2QueryXMLError(w, r, &protocol.AWSError{
			Code:       "MissingParameter",
			Message:    "GroupId is required",
			HTTPStatus: http.StatusBadRequest,
		})
		return
	}
	perms := parseIpPermissions(r)
	if len(perms) == 0 {
		protocol.WriteEC2QueryXMLError(w, r, &protocol.AWSError{
			Code:       "MissingParameter",
			Message:    "IpPermissions are required",
			HTTPStatus: http.StatusBadRequest,
		})
		return
	}

	perms, aerr := h.authorizePermissions(r.Context(), groupID, true, perms)
	if aerr != nil {
		protocol.WriteEC2QueryXMLError(w, r, aerr)
		return
	}

	protocol.WriteQueryXML(w, r, http.StatusOK, &xmlAuthorizeSGEgressResponse{
		Xmlns:     ec2XMLNS,
		RequestID: protocol.RequestIDFromContext(r.Context()),
		Return:    true,
		RuleSet:   h.authorizedRules(groupID, true, perms),
	})
}

// ── RevokeSecurityGroupIngress ───────────────────────────────────────────────

// RevokeSecurityGroupIngress removes inbound rules from a security group.
func (h *Handler) RevokeSecurityGroupIngress(w http.ResponseWriter, r *http.Request) {
	groupID := r.FormValue("GroupId")
	if groupID == "" {
		protocol.WriteEC2QueryXMLError(w, r, &protocol.AWSError{
			Code:       "MissingParameter",
			Message:    "GroupId is required",
			HTTPStatus: http.StatusBadRequest,
		})
		return
	}
	sg, aerr := h.store.getSecurityGroup(r.Context(), groupID)
	if aerr != nil {
		protocol.WriteEC2QueryXMLError(w, r, aerr)
		return
	}
	if aerr := revokeRules(sg, false, parseIpPermissions(r), parseIndexedParam(r, "SecurityGroupRuleId")); aerr != nil {
		protocol.WriteEC2QueryXMLError(w, r, aerr)
		return
	}

	if aerr := h.store.putSecurityGroup(r.Context(), sg); aerr != nil {
		protocol.WriteEC2QueryXMLError(w, r, aerr)
		return
	}

	protocol.WriteQueryXML(w, r, http.StatusOK, &xmlRevokeSGIngressResponse{
		Xmlns:     ec2XMLNS,
		RequestID: protocol.RequestIDFromContext(r.Context()),
		Return:    true,
	})
}

// ── RevokeSecurityGroupEgress ────────────────────────────────────────────────

// RevokeSecurityGroupEgress removes outbound rules from a security group.
func (h *Handler) RevokeSecurityGroupEgress(w http.ResponseWriter, r *http.Request) {
	groupID := r.FormValue("GroupId")
	if groupID == "" {
		protocol.WriteEC2QueryXMLError(w, r, &protocol.AWSError{
			Code:       "MissingParameter",
			Message:    "GroupId is required",
			HTTPStatus: http.StatusBadRequest,
		})
		return
	}
	sg, aerr := h.store.getSecurityGroup(r.Context(), groupID)
	if aerr != nil {
		protocol.WriteEC2QueryXMLError(w, r, aerr)
		return
	}
	if aerr := revokeRules(sg, true, parseIpPermissions(r), parseIndexedParam(r, "SecurityGroupRuleId")); aerr != nil {
		protocol.WriteEC2QueryXMLError(w, r, aerr)
		return
	}

	if aerr := h.store.putSecurityGroup(r.Context(), sg); aerr != nil {
		protocol.WriteEC2QueryXMLError(w, r, aerr)
		return
	}

	protocol.WriteQueryXML(w, r, http.StatusOK, &xmlRevokeSGEgressResponse{
		Xmlns:     ec2XMLNS,
		RequestID: protocol.RequestIDFromContext(r.Context()),
		Return:    true,
	})
}

// removePermission removes the first matching rule from the slice. Returns false if not found.
func removePermission(perms *[]IpPermission, target IpPermission) bool {
	for i, p := range *perms {
		if p.IpProtocol == target.IpProtocol && p.FromPort == target.FromPort && p.ToPort == target.ToPort {
			if matchIpRanges(p.IpRanges, target.IpRanges) && matchGroupPairs(p.UserIdGroupPairs, target.UserIdGroupPairs) {
				*perms = append((*perms)[:i], (*perms)[i+1:]...)
				return true
			}
		}
	}
	return false
}

// matchIpRanges checks whether two IpRange slices match (by CidrIp).
func matchIpRanges(a, b []IpRange) bool {
	if len(a) != len(b) {
		return false
	}
	aSet := make(map[string]bool, len(a))
	for _, r := range a {
		aSet[r.CidrIp] = true
	}
	for _, r := range b {
		if !aSet[r.CidrIp] {
			return false
		}
	}
	return true
}

// matchGroupPairs checks whether two group lists name the same groups.
func matchGroupPairs(a, b []UserIdGroupPair) bool {
	if len(a) != len(b) {
		return false
	}
	aSet := make(map[string]bool, len(a))
	for _, g := range a {
		aSet[g.GroupId] = true
	}
	for _, g := range b {
		if !aSet[g.GroupId] {
			return false
		}
	}
	return true
}

// ── DescribeSecurityGroups ───────────────────────────────────────────────────

// DescribeSecurityGroups returns security groups, optionally filtered.
func (h *Handler) DescribeSecurityGroups(w http.ResponseWriter, r *http.Request) {
	resp, aerr := h.describeSecurityGroups(r.Context(), requestQuery(r, "GroupId"))
	writeDescribe(w, r, resp, aerr)
}

func (h *Handler) describeSecurityGroups(ctx context.Context, q describeQuery) (*xmlDescribeSecurityGroupsResponse, *protocol.AWSError) {
	filters, aerr := securityGroupFilters.parse(q.filters)
	if aerr != nil {
		return nil, aerr
	}
	requested := q.ids

	all, aerr := h.store.listSecurityGroups(ctx)
	if aerr != nil {
		return nil, aerr
	}
	if aerr := resolveIDs(securityGroupIDScope, requested, all, func(sg *SecurityGroup) string { return sg.GroupID }); aerr != nil {
		return nil, aerr
	}

	tagsView, aerr := h.tagViewFor(ctx, q.filters, true)
	if aerr != nil {
		return nil, aerr
	}

	items := make([]xmlSecurityGroup, 0, len(all))
	for _, sg := range all {
		if !requested.has(sg.GroupID) || !filters.matches(sg) {
			continue
		}
		tags, ok := tagsView.keep(sg.GroupID)
		if !ok {
			continue
		}

		items = append(items, xmlSecurityGroup{
			OwnerID:             h.cfg.AccountID,
			GroupID:             sg.GroupID,
			GroupName:           sg.GroupName,
			GroupDescription:    sg.Description,
			VpcID:               sg.VpcID,
			IpPermissions:       xmlPermissions(sg.IpPermissions),
			IpPermissionsEgress: xmlPermissions(sg.IpPermissionsEgress),
			TagSet:              xmlTagsOf(tags),
		})
	}

	return &xmlDescribeSecurityGroupsResponse{
		Xmlns:     ec2XMLNS,
		RequestID: protocol.RequestIDFromContext(ctx),
		Groups:    items,
	}, nil
}

// ── DescribeSubnets ──────────────────────────────────────────────────────────

// DescribeSubnets returns subnets, optionally filtered.
func (h *Handler) DescribeSubnets(w http.ResponseWriter, r *http.Request) {
	resp, aerr := h.describeSubnets(r.Context(), requestQuery(r, "SubnetId"))
	writeDescribe(w, r, resp, aerr)
}

func (h *Handler) describeSubnets(ctx context.Context, q describeQuery) (*xmlDescribeSubnetsResponse, *protocol.AWSError) {
	filters, aerr := subnetFilters.parse(q.filters)
	if aerr != nil {
		return nil, aerr
	}
	requested := q.ids

	// The default VPC's subnets are part of what a lookup expects to find, and
	// this is one of the reads that would observe their absence.
	h.ensureDefaultVPCQuietly(ctx)

	all, aerr := h.store.listSubnets(ctx)
	if aerr != nil {
		return nil, aerr
	}
	if aerr := resolveIDs(subnetIDScope, requested, all, func(sub *Subnet) string { return sub.SubnetID }); aerr != nil {
		return nil, aerr
	}

	tagsView, aerr := h.tagViewFor(ctx, q.filters, true)
	if aerr != nil {
		return nil, aerr
	}

	items := make([]xmlSubnet, 0, len(all))
	for _, sub := range all {
		if !requested.has(sub.SubnetID) || !filters.matches(sub) {
			continue
		}
		tags, ok := tagsView.keep(sub.SubnetID)
		if !ok {
			continue
		}
		items = append(items, xmlSubnet{
			SubnetID:                sub.SubnetID,
			State:                   sub.State,
			VpcID:                   sub.VpcID,
			CidrBlock:               sub.CidrBlock,
			AvailabilityZone:        sub.AvailabilityZone,
			AvailableIPAddressCount: 251,
			DefaultForAz:            false,
			MapPublicIPOnLaunch:     sub.MapPublicIpOnLaunch,
			TagSet:                  typedTagsOf(tags),
		})
	}

	return &xmlDescribeSubnetsResponse{
		Xmlns:     ec2XMLNS,
		RequestID: protocol.RequestIDFromContext(ctx),
		Subnets:   items,
	}, nil
}

// xmlPermissions renders stored permissions as DescribeSecurityGroups lists them.
func xmlPermissions(perms []IpPermission) []xmlIpPermission {
	out := make([]xmlIpPermission, 0, len(perms))
	for _, p := range perms {
		ranges := make([]xmlIpRange, 0, len(p.IpRanges))
		for _, r := range p.IpRanges {
			ranges = append(ranges, xmlIpRange(r))
		}
		var groups *xmlGroupSet
		if len(p.UserIdGroupPairs) > 0 {
			groups = &xmlGroupSet{}
			for _, g := range p.UserIdGroupPairs {
				groups.Items = append(groups.Items, xmlUserIdGroupPair(g))
			}
		}
		out = append(out, xmlIpPermission{
			IpProtocol: p.IpProtocol,
			FromPort:   p.FromPort,
			ToPort:     p.ToPort,
			Groups:     groups,
			IpRanges:   ranges,
		})
	}
	return out
}
