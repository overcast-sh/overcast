package ec2

// handler_networkacl.go — DescribeNetworkAcls over the default network ACL
// every VPC is created with.

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"strings"

	"github.com/overcast-sh/overcast/internal/protocol"
)

type xmlDescribeNetworkAclsResponse struct {
	XMLName       xml.Name        `xml:"DescribeNetworkAclsResponse"`
	Xmlns         string          `xml:"xmlns,attr"`
	RequestID     string          `xml:"requestId"`
	NetworkAclSet []xmlNetworkAcl `xml:"networkAclSet>item"`
}

type xmlNetworkAcl struct {
	NetworkAclID   string                   `xml:"networkAclId"`
	VpcID          string                   `xml:"vpcId"`
	Default        bool                     `xml:"default"`
	EntrySet       []xmlNetworkAclEntry     `xml:"entrySet>item"`
	AssociationSet []xmlNetworkAclAssociate `xml:"associationSet>item"`
	TagSet         []xmlTag                 `xml:"tagSet>item,omitempty"`
	OwnerID        string                   `xml:"ownerId"`
}

type xmlNetworkAclEntry struct {
	RuleNumber int    `xml:"ruleNumber"`
	Protocol   string `xml:"protocol"`
	RuleAction string `xml:"ruleAction"`
	Egress     bool   `xml:"egress"`
	CidrBlock  string `xml:"cidrBlock"`
}

type xmlNetworkAclAssociate struct {
	NetworkAclAssociationID string `xml:"networkAclAssociationId"`
	NetworkAclID            string `xml:"networkAclId"`
	SubnetID                string `xml:"subnetId"`
}

// networkAclView is what a filter selects against: the ACL and the subnets it
// is associated with.
type networkAclView struct {
	acl     *NetworkAcl
	subnets []*Subnet
}

var networkAclFilters = declareFilters(filterSpec[*networkAclView]{
	op:     "DescribeNetworkAcls",
	tagged: true,
	attrs: map[string]filterAttr[*networkAclView]{
		"association.association-id": listAttr(func(v *networkAclView) []string {
			return mapped(v.subnets, func(s *Subnet) string { return networkAclAssociationID(s.SubnetID) })
		}),
		"association.network-acl-id": listAttr(func(v *networkAclView) []string {
			return mapped(v.subnets, func(*Subnet) string { return v.acl.NetworkAclID })
		}),
		"association.subnet-id": listAttr(func(v *networkAclView) []string {
			return mapped(v.subnets, func(s *Subnet) string { return s.SubnetID })
		}),
		"default":        boolAttr(func(v *networkAclView) bool { return v.acl.IsDefault }),
		"network-acl-id": attr(func(v *networkAclView) string { return v.acl.NetworkAclID }),
		"vpc-id":         attr(func(v *networkAclView) string { return v.acl.VpcID }),
	},
})

// networkAclAssociationID derives the association id from the subnet it is
// for, so it is the same on every describe without being stored.
func networkAclAssociationID(subnetID string) string {
	return "aclassoc-" + strings.TrimPrefix(subnetID, "subnet-")
}

// putDefaultNetworkAcl creates the VPC's default network ACL.
func (h *Handler) putDefaultNetworkAcl(ctx context.Context, vpcID string) *protocol.AWSError {
	return h.store.putNetworkAcl(ctx, &NetworkAcl{
		NetworkAclID: fmt.Sprintf("acl-%s", shortID()),
		VpcID:        vpcID,
		IsDefault:    true,
	})
}

// DescribeNetworkAcls lists network ACLs, optionally filtered.
func (h *Handler) DescribeNetworkAcls(w http.ResponseWriter, r *http.Request) {
	resp, aerr := h.describeNetworkAcls(r.Context(), requestQuery(r, "NetworkAclId"))
	writeDescribe(w, r, resp, aerr)
}

func (h *Handler) describeNetworkAcls(ctx context.Context, q describeQuery) (*xmlDescribeNetworkAclsResponse, *protocol.AWSError) {
	filters, aerr := networkAclFilters.parse(q.filters)
	if aerr != nil {
		return nil, aerr
	}
	h.ensureDefaultVPCQuietly(ctx)

	acls, aerr := h.store.listNetworkAcls(ctx)
	if aerr != nil {
		return nil, aerr
	}
	subnets, aerr := h.store.listSubnets(ctx)
	if aerr != nil {
		return nil, aerr
	}
	tagsView, aerr := h.tagViewFor(ctx, q.filters, true)
	if aerr != nil {
		return nil, aerr
	}

	if aerr := resolveIDs(networkAclIDScope, q.ids, acls, func(a *NetworkAcl) string { return a.NetworkAclID }); aerr != nil {
		return nil, aerr
	}

	items := make([]xmlNetworkAcl, 0, len(acls))
	for _, acl := range acls {
		if !q.ids.has(acl.NetworkAclID) {
			continue
		}
		// Every subnet of the VPC is associated with the default ACL: custom
		// ACLs and ReplaceNetworkAclAssociation do not exist here.
		view := &networkAclView{acl: acl}
		for _, s := range subnets {
			if s.VpcID == acl.VpcID {
				view.subnets = append(view.subnets, s)
			}
		}
		if !filters.matches(view) {
			continue
		}
		tags, ok := tagsView.keep(acl.NetworkAclID)
		if !ok {
			continue
		}
		items = append(items, h.networkAclToXML(view, tags))
	}
	return &xmlDescribeNetworkAclsResponse{
		Xmlns:         ec2XMLNS,
		RequestID:     protocol.RequestIDFromContext(ctx),
		NetworkAclSet: items,
	}, nil
}

// networkAclToXML draws a default ACL: AWS's allow-all and deny-all IPv4
// entries in each direction, and one association per subnet of the VPC.
func (h *Handler) networkAclToXML(v *networkAclView, tags []Tag) xmlNetworkAcl {
	entries := make([]xmlNetworkAclEntry, 0, 4)
	for _, egress := range []bool{true, false} {
		entries = append(entries,
			xmlNetworkAclEntry{RuleNumber: 100, Protocol: "-1", RuleAction: "allow", Egress: egress, CidrBlock: "0.0.0.0/0"},
			xmlNetworkAclEntry{RuleNumber: 32767, Protocol: "-1", RuleAction: "deny", Egress: egress, CidrBlock: "0.0.0.0/0"},
		)
	}
	assocs := make([]xmlNetworkAclAssociate, 0, len(v.subnets))
	for _, s := range v.subnets {
		assocs = append(assocs, xmlNetworkAclAssociate{
			NetworkAclAssociationID: networkAclAssociationID(s.SubnetID),
			NetworkAclID:            v.acl.NetworkAclID,
			SubnetID:                s.SubnetID,
		})
	}
	return xmlNetworkAcl{
		NetworkAclID:   v.acl.NetworkAclID,
		VpcID:          v.acl.VpcID,
		Default:        v.acl.IsDefault,
		EntrySet:       entries,
		AssociationSet: assocs,
		TagSet:         xmlTagsOf(tags),
		OwnerID:        h.cfg.AccountID,
	}
}
