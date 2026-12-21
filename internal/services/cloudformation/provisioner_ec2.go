package cloudformation

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"

	"github.com/overcast-sh/overcast/internal/config"
)

func applyEC2Tags(ctx context.Context, router http.Handler, region, resourceID string, tags any) error {
	items, ok := tags.([]any)
	if !ok || len(items) == 0 || resourceID == "" {
		return nil
	}
	params := map[string]string{
		"Action":       "CreateTags",
		"Version":      "2016-11-15",
		"ResourceId.1": resourceID,
	}
	idx := 1
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		key, _ := m["Key"].(string)
		if key == "" {
			continue
		}
		value := ""
		if raw, ok := m["Value"]; ok && raw != nil {
			value = fmt.Sprint(raw)
		}
		prefix := "Tag." + strconv.Itoa(idx) + "."
		params[prefix+"Key"] = key
		params[prefix+"Value"] = value
		idx++
	}
	if idx == 1 {
		return nil
	}
	_, err := internalQuery(ctx, router, region, params)
	return err
}

// ── XML response types for EC2 ─────────────────────────────────────────────

type ec2CreateVpcResponse struct {
	XMLName xml.Name `xml:"CreateVpcResponse"`
	Vpc     struct {
		VpcID     string `xml:"vpcId"`
		CidrBlock string `xml:"cidrBlock"`
		State     string `xml:"state"`
	} `xml:"vpc"`
}

type ec2CreateSubnetResponse struct {
	XMLName xml.Name `xml:"CreateSubnetResponse"`
	Subnet  struct {
		SubnetID         string `xml:"subnetId"`
		VpcID            string `xml:"vpcId"`
		CidrBlock        string `xml:"cidrBlock"`
		AvailabilityZone string `xml:"availabilityZone"`
	} `xml:"subnet"`
}

type ec2CreateSGResponse struct {
	XMLName xml.Name `xml:"CreateSecurityGroupResponse"`
	GroupID string   `xml:"groupId"`
}

type ec2CreateIGWResponse struct {
	XMLName         xml.Name `xml:"CreateInternetGatewayResponse"`
	InternetGateway struct {
		InternetGatewayID string `xml:"internetGatewayId"`
	} `xml:"internetGateway"`
}

type ec2CreateVPNGatewayResponse struct {
	XMLName    xml.Name `xml:"CreateVpnGatewayResponse"`
	VpnGateway struct {
		VpnGatewayID string `xml:"vpnGatewayId"`
	} `xml:"vpnGateway"`
}

type ec2CreateRouteTableResponse struct {
	XMLName    xml.Name `xml:"CreateRouteTableResponse"`
	RouteTable struct {
		RouteTableID string `xml:"routeTableId"`
		VpcID        string `xml:"vpcId"`
	} `xml:"routeTable"`
}

type ec2AllocateAddressResponse struct {
	XMLName      xml.Name `xml:"AllocateAddressResponse"`
	PublicIP     string   `xml:"publicIp"`
	AllocationID string   `xml:"allocationId"`
	Domain       string   `xml:"domain"`
}

type ec2CreateNatGatewayResponse struct {
	XMLName    xml.Name `xml:"CreateNatGatewayResponse"`
	NatGateway struct {
		NatGatewayID string `xml:"natGatewayId"`
		SubnetID     string `xml:"subnetId"`
		VpcID        string `xml:"vpcId"`
		State        string `xml:"state"`
	} `xml:"natGateway"`
}

type ec2AssociateRouteTableResponse struct {
	XMLName       xml.Name `xml:"AssociateRouteTableResponse"`
	AssociationID string   `xml:"associationId"`
}

// ── AWS::EC2::VPC ──────────────────────────────────────────────────────────

type ec2VPCHandler struct{}

// applyVpcDNSAttributes issues ModifyVpcAttribute for whichever of
// EnableDnsSupport / EnableDnsHostnames the template sets. CDK's Vpc
// construct always sets both (enableDnsHostnames/enableDnsSupport default to
// true in the CDK L2, independent of the emulator's CreateVpc defaults), so
// leaving this unset is what silently reset a CDK-shaped VPC back to the
// emulator's own CreateVpc defaults. See #529.
func applyVpcDNSAttributes(ctx context.Context, router http.Handler, region, vpcID string, props map[string]any) error {
	params := map[string]string{
		"Action":  "ModifyVpcAttribute",
		"Version": "2016-11-15",
		"VpcId":   vpcID,
	}
	set := false
	if v, ok := props["EnableDnsSupport"]; ok {
		params["EnableDnsSupport.Value"] = strconv.FormatBool(asBool(v))
		set = true
	}
	if v, ok := props["EnableDnsHostnames"]; ok {
		params["EnableDnsHostnames.Value"] = strconv.FormatBool(asBool(v))
		set = true
	}
	if !set {
		return nil
	}
	_, err := internalQuery(ctx, router, region, params)
	return err
}

func (h *ec2VPCHandler) Create(ctx context.Context, router http.Handler, cfg *config.Config, props map[string]any, rCtx *resolveContext) (string, map[string]string, error) {
	cidr, _ := props["CidrBlock"].(string)
	if cidr == "" {
		cidr = "10.0.0.0/16"
	}

	params := map[string]string{
		"Action":  "CreateVpc",
		"Version": "2016-11-15",
	}
	params["CidrBlock"] = cidr
	if v, ok := props["InstanceTenancy"].(string); ok {
		params["InstanceTenancy"] = v
	}

	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	if err != nil {
		return "", nil, fmt.Errorf("CreateVpc: %w", err)
	}

	var resp ec2CreateVpcResponse
	if err := xml.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		return "", nil, fmt.Errorf("CreateVpc: parse response: %w", err)
	}
	if err := applyEC2Tags(ctx, router, rCtx.Region, resp.Vpc.VpcID, props["Tags"]); err != nil {
		return "", nil, fmt.Errorf("CreateVpc tags: %w", err)
	}
	if err := applyVpcDNSAttributes(ctx, router, rCtx.Region, resp.Vpc.VpcID, props); err != nil {
		return "", nil, fmt.Errorf("CreateVpc dns attributes: %w", err)
	}

	attrs := map[string]string{
		"VpcId":     resp.Vpc.VpcID,
		"CidrBlock": cidr,
	}
	return resp.Vpc.VpcID, attrs, nil
}

// Update re-applies the DNS attributes and tags in place. CidrBlock and
// InstanceTenancy both require replacement on real AWS (CloudFormation's own
// VPC resource provider does not support updating either in place), so a
// template that changes either falls back to delete+create like it would
// against real CloudFormation.
func (h *ec2VPCHandler) Update(ctx context.Context, router http.Handler, cfg *config.Config, physicalID string, props map[string]any, oldProps map[string]any, rCtx *resolveContext) (string, map[string]string, error) {
	newCidr, _ := props["CidrBlock"].(string)
	oldCidr, _ := oldProps["CidrBlock"].(string)
	if newCidr != "" && newCidr != oldCidr {
		return "", nil, errReplacementRequired
	}
	if _, ok := props["InstanceTenancy"]; ok {
		if fmt.Sprint(props["InstanceTenancy"]) != fmt.Sprint(oldProps["InstanceTenancy"]) {
			return "", nil, errReplacementRequired
		}
	}

	if err := applyVpcDNSAttributes(ctx, router, rCtx.Region, physicalID, props); err != nil {
		return "", nil, fmt.Errorf("ModifyVpcAttribute: %w", err)
	}
	if err := applyEC2Tags(ctx, router, rCtx.Region, physicalID, props["Tags"]); err != nil {
		return "", nil, fmt.Errorf("ModifyVpcAttribute tags: %w", err)
	}
	cidr := oldCidr
	if newCidr != "" {
		cidr = newCidr
	}
	attrs := map[string]string{
		"VpcId":     physicalID,
		"CidrBlock": cidr,
	}
	return physicalID, attrs, nil
}

func (h *ec2VPCHandler) Delete(ctx context.Context, router http.Handler, cfg *config.Config, physicalID string, rCtx *resolveContext) error {
	params := map[string]string{
		"Action":  "DeleteVpc",
		"Version": "2016-11-15",
		"VpcId":   physicalID,
	}
	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	return teardownError("DeleteVpc", rec, err)
}

// ── AWS::EC2::Subnet ───────────────────────────────────────────────────────

type ec2SubnetHandler struct{}

// applySubnetMapPublicIP issues ModifySubnetAttribute when the template sets
// MapPublicIpOnLaunch. CDK sets this true on every public subnet it
// generates, so leaving it unset is what silently reset a CDK-shaped public
// subnet back to the emulator's CreateSubnet default of false. See #529.
func applySubnetMapPublicIP(ctx context.Context, router http.Handler, region, subnetID string, props map[string]any) error {
	v, ok := props["MapPublicIpOnLaunch"]
	if !ok {
		return nil
	}
	params := map[string]string{
		"Action":                    "ModifySubnetAttribute",
		"Version":                   "2016-11-15",
		"SubnetId":                  subnetID,
		"MapPublicIpOnLaunch.Value": strconv.FormatBool(asBool(v)),
	}
	_, err := internalQuery(ctx, router, region, params)
	return err
}

func (h *ec2SubnetHandler) Create(ctx context.Context, router http.Handler, cfg *config.Config, props map[string]any, rCtx *resolveContext) (string, map[string]string, error) {
	params := map[string]string{
		"Action":  "CreateSubnet",
		"Version": "2016-11-15",
	}
	if v, _ := props["VpcId"].(string); v != "" {
		params["VpcId"] = v
	}
	if v, _ := props["CidrBlock"].(string); v != "" {
		params["CidrBlock"] = v
	}
	if v, _ := props["AvailabilityZone"].(string); v != "" {
		params["AvailabilityZone"] = v
	}

	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	if err != nil {
		return "", nil, fmt.Errorf("CreateSubnet: %w", err)
	}

	var resp ec2CreateSubnetResponse
	if err := xml.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		return "", nil, fmt.Errorf("CreateSubnet: parse response: %w", err)
	}
	if err := applyEC2Tags(ctx, router, rCtx.Region, resp.Subnet.SubnetID, props["Tags"]); err != nil {
		return "", nil, fmt.Errorf("CreateSubnet tags: %w", err)
	}
	if err := applySubnetMapPublicIP(ctx, router, rCtx.Region, resp.Subnet.SubnetID, props); err != nil {
		return "", nil, fmt.Errorf("CreateSubnet map-public-ip: %w", err)
	}

	attrs := map[string]string{
		"SubnetId":         resp.Subnet.SubnetID,
		"VpcId":            resp.Subnet.VpcID,
		"CidrBlock":        resp.Subnet.CidrBlock,
		"AvailabilityZone": resp.Subnet.AvailabilityZone,
	}
	return resp.Subnet.SubnetID, attrs, nil
}

// Update re-applies MapPublicIpOnLaunch and tags in place. VpcId,
// CidrBlock, and AvailabilityZone are all immutable on a subnet in real AWS
// (each requires replacement), so a template that changes any of them falls
// back to delete+create like it would against real CloudFormation.
func (h *ec2SubnetHandler) Update(ctx context.Context, router http.Handler, cfg *config.Config, physicalID string, props map[string]any, oldProps map[string]any, rCtx *resolveContext) (string, map[string]string, error) {
	for _, key := range []string{"VpcId", "CidrBlock", "AvailabilityZone"} {
		newV, _ := props[key].(string)
		oldV, _ := oldProps[key].(string)
		if newV != "" && newV != oldV {
			return "", nil, errReplacementRequired
		}
	}

	if err := applySubnetMapPublicIP(ctx, router, rCtx.Region, physicalID, props); err != nil {
		return "", nil, fmt.Errorf("ModifySubnetAttribute: %w", err)
	}
	if err := applyEC2Tags(ctx, router, rCtx.Region, physicalID, props["Tags"]); err != nil {
		return "", nil, fmt.Errorf("ModifySubnetAttribute tags: %w", err)
	}

	vpcID, _ := props["VpcId"].(string)
	cidr, _ := props["CidrBlock"].(string)
	az, _ := props["AvailabilityZone"].(string)
	if vpcID == "" {
		vpcID, _ = oldProps["VpcId"].(string)
	}
	if cidr == "" {
		cidr, _ = oldProps["CidrBlock"].(string)
	}
	if az == "" {
		az, _ = oldProps["AvailabilityZone"].(string)
	}
	attrs := map[string]string{
		"SubnetId":         physicalID,
		"VpcId":            vpcID,
		"CidrBlock":        cidr,
		"AvailabilityZone": az,
	}
	return physicalID, attrs, nil
}

func (h *ec2SubnetHandler) Delete(ctx context.Context, router http.Handler, cfg *config.Config, physicalID string, rCtx *resolveContext) error {
	params := map[string]string{
		"Action":   "DeleteSubnet",
		"Version":  "2016-11-15",
		"SubnetId": physicalID,
	}
	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	return teardownError("DeleteSubnet", rec, err)
}

// ── AWS::EC2::SecurityGroup ────────────────────────────────────────────────

type ec2SecurityGroupHandler struct{}

func (h *ec2SecurityGroupHandler) Create(ctx context.Context, router http.Handler, cfg *config.Config, props map[string]any, rCtx *resolveContext) (string, map[string]string, error) {
	groupName, _ := props["GroupName"].(string)
	if groupName == "" {
		// GroupName is 255 characters of a wide punctuation set; the only
		// positional rule is that it cannot start with "sg-", which a stack
		// name cannot do either.
		groupName = rCtx.generatedName()
	}
	groupDesc, _ := props["GroupDescription"].(string)
	if groupDesc == "" {
		groupDesc = groupName
	}

	params := map[string]string{
		"Action":           "CreateSecurityGroup",
		"Version":          "2016-11-15",
		"GroupName":        groupName,
		"GroupDescription": groupDesc,
	}
	if v, _ := props["VpcId"].(string); v != "" {
		params["VpcId"] = v
	}

	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	if err != nil {
		return "", nil, fmt.Errorf("CreateSecurityGroup: %w", err)
	}

	var resp ec2CreateSGResponse
	if err := xml.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		return "", nil, fmt.Errorf("CreateSecurityGroup: parse response: %w", err)
	}

	groupID := resp.GroupID
	if err := applyEC2Tags(ctx, router, rCtx.Region, groupID, props["Tags"]); err != nil {
		return "", nil, fmt.Errorf("CreateSecurityGroup tags: %w", err)
	}

	// Add inline ingress rules if specified.
	if rules, ok := props["SecurityGroupIngress"].([]any); ok {
		for i, rule := range rules {
			ruleMap, ok := rule.(map[string]any)
			if !ok {
				continue
			}
			p := map[string]string{
				"Action":  "AuthorizeSecurityGroupIngress",
				"Version": "2016-11-15",
				"GroupId": groupID,
			}
			if v, _ := ruleMap["IpProtocol"].(string); v != "" {
				p["IpPermissions.1.IpProtocol"] = v
			}
			if v := fmt.Sprintf("%v", ruleMap["FromPort"]); v != "" && v != "<nil>" {
				p["IpPermissions.1.FromPort"] = v
			}
			if v := fmt.Sprintf("%v", ruleMap["ToPort"]); v != "" && v != "<nil>" {
				p["IpPermissions.1.ToPort"] = v
			}
			if cidr, _ := ruleMap["CidrIp"].(string); cidr != "" {
				p["IpPermissions.1.IpRanges.1.CidrIp"] = cidr
			}
			if rec, err := internalQuery(ctx, router, rCtx.Region, p); err != nil && !ec2DuplicatePermission(rec) {
				return "", nil, fmt.Errorf("AuthorizeSecurityGroupIngress rule %d: %w", i, err)
			}
		}
	}

	// Add inline egress rules if specified.
	if rules, ok := props["SecurityGroupEgress"].([]any); ok {
		for i, rule := range rules {
			ruleMap, ok := rule.(map[string]any)
			if !ok {
				continue
			}
			p := map[string]string{
				"Action":  "AuthorizeSecurityGroupEgress",
				"Version": "2016-11-15",
				"GroupId": groupID,
			}
			if v, _ := ruleMap["IpProtocol"].(string); v != "" {
				p["IpPermissions.1.IpProtocol"] = v
			}
			if v := fmt.Sprintf("%v", ruleMap["FromPort"]); v != "" && v != "<nil>" {
				p["IpPermissions.1.FromPort"] = v
			}
			if v := fmt.Sprintf("%v", ruleMap["ToPort"]); v != "" && v != "<nil>" {
				p["IpPermissions.1.ToPort"] = v
			}
			if cidr, _ := ruleMap["CidrIp"].(string); cidr != "" {
				p["IpPermissions.1.IpRanges.1.CidrIp"] = cidr
			}
			if rec, err := internalQuery(ctx, router, rCtx.Region, p); err != nil && !ec2DuplicatePermission(rec) {
				return "", nil, fmt.Errorf("AuthorizeSecurityGroupEgress rule %d: %w", i, err)
			}
		}
	}

	vpcID, _ := props["VpcId"].(string)
	attrs := map[string]string{
		"GroupId": groupID,
		"VpcId":   vpcID,
	}
	return groupID, attrs, nil
}

// ec2DuplicatePermission reports whether a failed Authorize call answered
// InvalidPermission.Duplicate. CloudFormation treats a template rule the group
// already holds as applied: a new group starts with an allow-all egress rule,
// and CDK's allowAllOutbound writes the same rule inline.
func ec2DuplicatePermission(rec *httptest.ResponseRecorder) bool {
	return rec != nil && strings.Contains(rec.Body.String(), "InvalidPermission.Duplicate")
}

func (h *ec2SecurityGroupHandler) Delete(ctx context.Context, router http.Handler, cfg *config.Config, physicalID string, rCtx *resolveContext) error {
	params := map[string]string{
		"Action":  "DeleteSecurityGroup",
		"Version": "2016-11-15",
		"GroupId": physicalID,
	}
	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	return teardownError("DeleteSecurityGroup", rec, err)
}

// ── AWS::EC2::InternetGateway ──────────────────────────────────────────────

type ec2InternetGatewayHandler struct{}

func (h *ec2InternetGatewayHandler) Create(ctx context.Context, router http.Handler, cfg *config.Config, props map[string]any, rCtx *resolveContext) (string, map[string]string, error) {
	params := map[string]string{
		"Action":  "CreateInternetGateway",
		"Version": "2016-11-15",
	}

	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	if err != nil {
		return "", nil, fmt.Errorf("CreateInternetGateway: %w", err)
	}

	var resp ec2CreateIGWResponse
	if err := xml.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		return "", nil, fmt.Errorf("CreateInternetGateway: parse response: %w", err)
	}

	igwID := resp.InternetGateway.InternetGatewayID
	if err := applyEC2Tags(ctx, router, rCtx.Region, igwID, props["Tags"]); err != nil {
		return "", nil, fmt.Errorf("CreateInternetGateway tags: %w", err)
	}
	attrs := map[string]string{
		"InternetGatewayId": igwID,
	}
	return igwID, attrs, nil
}

func (h *ec2InternetGatewayHandler) Delete(ctx context.Context, router http.Handler, cfg *config.Config, physicalID string, rCtx *resolveContext) error {
	params := map[string]string{
		"Action":            "DeleteInternetGateway",
		"Version":           "2016-11-15",
		"InternetGatewayId": physicalID,
	}
	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	return teardownError("DeleteInternetGateway", rec, err)
}

// ── AWS::EC2::VPNGateway ───────────────────────────────────────────────────

type ec2VPNGatewayHandler struct{}

func (h *ec2VPNGatewayHandler) Create(ctx context.Context, router http.Handler, cfg *config.Config, props map[string]any, rCtx *resolveContext) (string, map[string]string, error) {
	params := map[string]string{
		"Action":  "CreateVpnGateway",
		"Version": "2016-11-15",
		"Type":    "ipsec.1",
	}
	if v, _ := props["Type"].(string); v != "" {
		params["Type"] = v
	}
	if v, ok := props["AmazonSideAsn"]; ok {
		params["AmazonSideAsn"] = fmt.Sprint(v)
	}
	if v, _ := props["AvailabilityZone"].(string); v != "" {
		params["AvailabilityZone"] = v
	}

	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	if err != nil {
		return "", nil, fmt.Errorf("CreateVpnGateway: %w", err)
	}

	var resp ec2CreateVPNGatewayResponse
	if err := xml.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		return "", nil, fmt.Errorf("CreateVpnGateway: parse response: %w", err)
	}
	vgwID := resp.VpnGateway.VpnGatewayID
	return vgwID, map[string]string{"VpnGatewayId": vgwID}, nil
}

func (h *ec2VPNGatewayHandler) Delete(ctx context.Context, router http.Handler, cfg *config.Config, physicalID string, rCtx *resolveContext) error {
	params := map[string]string{
		"Action":       "DeleteVpnGateway",
		"Version":      "2016-11-15",
		"VpnGatewayId": physicalID,
	}
	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	return teardownError("DeleteVpnGateway", rec, err)
}

// ── AWS::EC2::VPCGatewayAttachment ─────────────────────────────────────────

type ec2VPCGatewayAttachmentHandler struct{}

func (h *ec2VPCGatewayAttachmentHandler) Create(ctx context.Context, router http.Handler, cfg *config.Config, props map[string]any, rCtx *resolveContext) (string, map[string]string, error) {
	vpcID, _ := props["VpcId"].(string)
	igwID, _ := props["InternetGatewayId"].(string)
	vgwID, _ := props["VpnGatewayId"].(string)
	if vgwID != "" {
		params := map[string]string{
			"Action":       "AttachVpnGateway",
			"Version":      "2016-11-15",
			"VpnGatewayId": vgwID,
			"VpcId":        vpcID,
		}
		if _, err := internalQuery(ctx, router, rCtx.Region, params); err != nil {
			return "", nil, fmt.Errorf("AttachVpnGateway: %w", err)
		}
		return vpcID + "|vpn|" + vgwID, nil, nil
	}

	params := map[string]string{
		"Action":            "AttachInternetGateway",
		"Version":           "2016-11-15",
		"InternetGatewayId": igwID,
		"VpcId":             vpcID,
	}

	if _, err := internalQuery(ctx, router, rCtx.Region, params); err != nil {
		return "", nil, fmt.Errorf("AttachInternetGateway: %w", err)
	}

	// Store both IDs so we can detach on delete.
	physicalID := vpcID + "|igw|" + igwID
	return physicalID, nil, nil
}

func (h *ec2VPCGatewayAttachmentHandler) Delete(ctx context.Context, router http.Handler, cfg *config.Config, physicalID string, rCtx *resolveContext) error {
	parts := strings.SplitN(physicalID, "|", 3)
	if len(parts) == 2 {
		params := map[string]string{
			"Action":            "DetachInternetGateway",
			"Version":           "2016-11-15",
			"InternetGatewayId": parts[1],
			"VpcId":             parts[0],
		}
		rec, err := internalQuery(ctx, router, rCtx.Region, params)
		return teardownError("DetachInternetGateway", rec, err)
	}
	if len(parts) != 3 {
		return fmt.Errorf("VPCGatewayAttachment: invalid physical ID: %s", physicalID)
	}
	if parts[1] == "vpn" {
		params := map[string]string{
			"Action":       "DetachVpnGateway",
			"Version":      "2016-11-15",
			"VpnGatewayId": parts[2],
			"VpcId":        parts[0],
		}
		rec, err := internalQuery(ctx, router, rCtx.Region, params)
		return teardownError("DetachVpnGateway", rec, err)
	}
	params := map[string]string{
		"Action":            "DetachInternetGateway",
		"Version":           "2016-11-15",
		"InternetGatewayId": parts[2],
		"VpcId":             parts[0],
	}
	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	return teardownError("DetachInternetGateway", rec, err)
}

// ── AWS::EC2::RouteTable ───────────────────────────────────────────────────

type ec2RouteTableHandler struct{}

func (h *ec2RouteTableHandler) Create(ctx context.Context, router http.Handler, cfg *config.Config, props map[string]any, rCtx *resolveContext) (string, map[string]string, error) {
	params := map[string]string{
		"Action":  "CreateRouteTable",
		"Version": "2016-11-15",
	}
	if v, _ := props["VpcId"].(string); v != "" {
		params["VpcId"] = v
	}

	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	if err != nil {
		return "", nil, fmt.Errorf("CreateRouteTable: %w", err)
	}

	var resp ec2CreateRouteTableResponse
	if err := xml.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		return "", nil, fmt.Errorf("CreateRouteTable: parse response: %w", err)
	}

	rtID := resp.RouteTable.RouteTableID
	if err := applyEC2Tags(ctx, router, rCtx.Region, rtID, props["Tags"]); err != nil {
		return "", nil, fmt.Errorf("CreateRouteTable tags: %w", err)
	}
	attrs := map[string]string{
		"RouteTableId": rtID,
	}
	return rtID, attrs, nil
}

func (h *ec2RouteTableHandler) Delete(ctx context.Context, router http.Handler, cfg *config.Config, physicalID string, rCtx *resolveContext) error {
	params := map[string]string{
		"Action":       "DeleteRouteTable",
		"Version":      "2016-11-15",
		"RouteTableId": physicalID,
	}
	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	return teardownError("DeleteRouteTable", rec, err)
}

// ── AWS::EC2::Route ────────────────────────────────────────────────────────

type ec2RouteHandler struct{}

func (h *ec2RouteHandler) Create(ctx context.Context, router http.Handler, cfg *config.Config, props map[string]any, rCtx *resolveContext) (string, map[string]string, error) {
	rtID, _ := props["RouteTableId"].(string)
	destCidr, _ := props["DestinationCidrBlock"].(string)

	params := map[string]string{
		"Action":               "CreateRoute",
		"Version":              "2016-11-15",
		"RouteTableId":         rtID,
		"DestinationCidrBlock": destCidr,
	}
	if v, _ := props["GatewayId"].(string); v != "" {
		params["GatewayId"] = v
	}
	if v, _ := props["NatGatewayId"].(string); v != "" {
		params["NatGatewayId"] = v
	}

	if _, err := internalQuery(ctx, router, rCtx.Region, params); err != nil {
		return "", nil, fmt.Errorf("CreateRoute: %w", err)
	}

	// Physical ID: compose route table + destination for delete.
	physicalID := rtID + "|" + destCidr
	return physicalID, nil, nil
}

func (h *ec2RouteHandler) Delete(ctx context.Context, router http.Handler, cfg *config.Config, physicalID string, rCtx *resolveContext) error {
	parts := strings.SplitN(physicalID, "|", 2)
	if len(parts) != 2 {
		return fmt.Errorf("Route: invalid physical ID: %s", physicalID)
	}
	params := map[string]string{
		"Action":               "DeleteRoute",
		"Version":              "2016-11-15",
		"RouteTableId":         parts[0],
		"DestinationCidrBlock": parts[1],
	}
	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	return teardownError("DeleteRoute", rec, err)
}

// ── AWS::EC2::SubnetRouteTableAssociation ──────────────────────────────────

type ec2SubnetRouteTableAssociationHandler struct{}

func (h *ec2SubnetRouteTableAssociationHandler) Create(ctx context.Context, router http.Handler, cfg *config.Config, props map[string]any, rCtx *resolveContext) (string, map[string]string, error) {
	params := map[string]string{
		"Action":  "AssociateRouteTable",
		"Version": "2016-11-15",
	}
	if v, _ := props["RouteTableId"].(string); v != "" {
		params["RouteTableId"] = v
	}
	if v, _ := props["SubnetId"].(string); v != "" {
		params["SubnetId"] = v
	}

	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	if err != nil {
		return "", nil, fmt.Errorf("AssociateRouteTable: %w", err)
	}

	var resp ec2AssociateRouteTableResponse
	if err := xml.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		return "", nil, fmt.Errorf("AssociateRouteTable: parse response: %w", err)
	}

	return resp.AssociationID, nil, nil
}

func (h *ec2SubnetRouteTableAssociationHandler) Delete(ctx context.Context, router http.Handler, cfg *config.Config, physicalID string, rCtx *resolveContext) error {
	params := map[string]string{
		"Action":        "DisassociateRouteTable",
		"Version":       "2016-11-15",
		"AssociationId": physicalID,
	}
	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	return teardownError("DisassociateRouteTable", rec, err)
}

// ── AWS::EC2::EIP ──────────────────────────────────────────────────────────

type ec2EIPHandler struct{}

func (h *ec2EIPHandler) Create(ctx context.Context, router http.Handler, cfg *config.Config, props map[string]any, rCtx *resolveContext) (string, map[string]string, error) {
	domain, _ := props["Domain"].(string)
	if domain == "" {
		domain = "vpc"
	}
	params := map[string]string{
		"Action":  "AllocateAddress",
		"Version": "2016-11-15",
		"Domain":  domain,
	}

	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	if err != nil {
		return "", nil, fmt.Errorf("AllocateAddress: %w", err)
	}

	var resp ec2AllocateAddressResponse
	if err := xml.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		return "", nil, fmt.Errorf("AllocateAddress: parse response: %w", err)
	}
	if err := applyEC2Tags(ctx, router, rCtx.Region, resp.AllocationID, props["Tags"]); err != nil {
		return "", nil, fmt.Errorf("AllocateAddress tags: %w", err)
	}

	attrs := map[string]string{
		"AllocationId": resp.AllocationID,
		"PublicIp":     resp.PublicIP,
	}
	return resp.AllocationID, attrs, nil
}

func (h *ec2EIPHandler) Delete(ctx context.Context, router http.Handler, cfg *config.Config, physicalID string, rCtx *resolveContext) error {
	params := map[string]string{
		"Action":       "ReleaseAddress",
		"Version":      "2016-11-15",
		"AllocationId": physicalID,
	}
	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	return teardownError("ReleaseAddress", rec, err)
}

// ── AWS::EC2::NatGateway ───────────────────────────────────────────────────

type ec2NatGatewayHandler struct{}

func (h *ec2NatGatewayHandler) Create(ctx context.Context, router http.Handler, cfg *config.Config, props map[string]any, rCtx *resolveContext) (string, map[string]string, error) {
	params := map[string]string{
		"Action":  "CreateNatGateway",
		"Version": "2016-11-15",
	}
	if v, _ := props["SubnetId"].(string); v != "" {
		params["SubnetId"] = v
	}
	if v, _ := props["AllocationId"].(string); v != "" {
		params["AllocationId"] = v
	}

	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	if err != nil {
		return "", nil, fmt.Errorf("CreateNatGateway: %w", err)
	}

	var resp ec2CreateNatGatewayResponse
	if err := xml.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		return "", nil, fmt.Errorf("CreateNatGateway: parse response: %w", err)
	}

	natID := resp.NatGateway.NatGatewayID
	if err := applyEC2Tags(ctx, router, rCtx.Region, natID, props["Tags"]); err != nil {
		return "", nil, fmt.Errorf("CreateNatGateway tags: %w", err)
	}
	attrs := map[string]string{
		"NatGatewayId": natID,
	}
	return natID, attrs, nil
}

func (h *ec2NatGatewayHandler) Delete(ctx context.Context, router http.Handler, cfg *config.Config, physicalID string, rCtx *resolveContext) error {
	params := map[string]string{
		"Action":       "DeleteNatGateway",
		"Version":      "2016-11-15",
		"NatGatewayId": physicalID,
	}
	rec, err := internalQuery(ctx, router, rCtx.Region, params)
	return teardownError("DeleteNatGateway", rec, err)
}
