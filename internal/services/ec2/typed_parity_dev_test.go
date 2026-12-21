//go:build dev

package ec2

// typed_parity_dev_test.go — the differential test that lets an operation be
// routed to the typed registry.
//
// Every operation in ec2TypedOps is answered by DispatchQuery from
// h.typedOp instead of h.ops. What makes that a safe change is not that the
// typed body looks right, but that both dispatch paths, handed the same
// request against the same state, produce the same bytes: same status, same
// XML, same error envelope. That is what this file checks, per operation, over
// a fixture seeded to make every filter and ID selection below actually
// discriminate.
//
// It is written as a table because the table is the audit. An operation cannot
// be in ec2TypedOps without a row here (TestTypedParity_coversEveryRoutedOp),
// so "which operations have been checked against legacy, with what request" is
// a question the file answers rather than a claim in a commit message.
//
// The `dev` tag is where Overcast's cross-check tests live; CI runs them in the
// `Test suite (-tags slim,dev)` job. Run locally with
// `go test -tags dev ./internal/services/ec2/...`.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/overcast-sh/overcast/internal/protocol"
	"github.com/overcast-sh/overcast/internal/protocol/codec"
)

// parityCase is one request put to both dispatch paths.
type parityCase struct {
	// name distinguishes the case in test output.
	name string
	// params are the request's parameters, less Action.
	params url.Values
}

// parityCases is every routed operation and the requests it is checked with.
//
// A case earns its place by discriminating: a filter that selects a subset of
// the fixture, an ID list that names one of several, a filter name the
// operation does not implement. A bare no-parameter call proves only that two
// unfiltered listings agree, which was already true before #754 for most of
// these — it is the filtered cases that were silently wrong.
func parityCases() map[string][]parityCase {
	unknown := filterParams("not-a-filter", "anything")
	return map[string][]parityCase{
		"DescribeRegions": {
			{name: "all", params: url.Values{}},
			{name: "by-name", params: filterParams("region-name", "eu-west-1")},
			{name: "wildcard", params: filterParams("region-name", "us-*")},
			{name: "unknown-filter", params: unknown},
		},
		"DescribeAvailabilityZones": {
			{name: "all", params: url.Values{}},
			{name: "by-zone", params: filterParams("zone-name", "us-east-1b")},
			{name: "unknown-filter", params: unknown},
		},
		"DescribeInstances": {
			{name: "all", params: url.Values{}},
			{name: "by-state", params: filterParams("instance-state-name", "running")},
			{name: "by-id", params: indexedParams("InstanceId", instanceParityRunning)},
			{name: "by-vpc", params: filterParams("vpc-id", vpcParityA)},
			{name: "by-tag", params: filterParams("tag:Role", "web")},
			{name: "tag-key", params: filterParams("tag-key", "Role")},
			{name: "no-match", params: filterParams("instance-state-name", "terminated")},
			{name: "unknown-filter", params: unknown},
			{name: "unknown-id", params: indexedParams("InstanceId", "i-00000000000000000")},
			{name: "malformed-id", params: indexedParams("InstanceId", "not-an-id")},
		},
		"DescribeInstanceTypes": {
			{name: "none-requested", params: url.Values{}},
			{name: "one", params: indexedParams("InstanceType", "t3.micro")},
			{name: "unknown-type", params: indexedParams("InstanceType", "zz.unknown")},
			{name: "unknown-filter", params: unknown},
		},
		"DescribeVpcs": {
			{name: "all", params: url.Values{}},
			{name: "by-id", params: indexedParams("VpcId", vpcParityA)},
			{name: "by-cidr", params: filterParams("cidr", "10.0.0.0/16")},
			{name: "is-default", params: filterParams("isDefault", "true")},
			{name: "by-tag", params: filterParams("tag:Name", "parity-*")},
			{name: "unknown-filter", params: unknown},
			{name: "unknown-id", params: indexedParams("VpcId", "vpc-00000000")},
			{name: "malformed-id", params: indexedParams("VpcId", "not-an-id")},
		},
		"DescribeSubnets": {
			{name: "all", params: url.Values{}},
			{name: "by-vpc", params: filterParams("vpc-id", vpcParityA)},
			{name: "by-id", params: indexedParams("SubnetId", subnetParityA)},
			{name: "by-az", params: filterParams("availability-zone", "us-east-1b")},
			{name: "unknown-filter", params: unknown},
			{name: "unknown-id", params: indexedParams("SubnetId", "subnet-00000000")},
			{name: "malformed-id", params: indexedParams("SubnetId", "not-an-id")},
		},
		"DescribeSecurityGroups": {
			{name: "all", params: url.Values{}},
			{name: "by-vpc", params: filterParams("vpc-id", vpcParityA)},
			{name: "by-id", params: indexedParams("GroupId", sgParityA)},
			{name: "by-name", params: filterParams("group-name", "parity-web")},
			{name: "unknown-filter", params: unknown},
			{name: "unknown-id", params: indexedParams("GroupId", "sg-00000000")},
			{name: "malformed-id", params: indexedParams("GroupId", "not-an-id")},
		},
		"DescribeImages": {
			{name: "all", params: url.Values{}},
			{name: "by-id", params: indexedParams("ImageId", "ami-12345678")},
			{name: "by-owner", params: filterParams("owner-id", "137112412989")},
			{name: "is-public", params: filterParams("is-public", "True")},
			{name: "unknown-filter", params: unknown},
		},
		"DescribeKeyPairs": {
			{name: "all", params: url.Values{}},
			{name: "by-name", params: indexedParams("KeyName", "parity-key")},
			{name: "by-filter", params: filterParams("key-name", "parity-key")},
			{name: "unknown-filter", params: unknown},
		},
		"DescribeRouteTables": {
			{name: "all", params: url.Values{}},
			{name: "by-vpc", params: filterParams("vpc-id", vpcParityA)},
			{name: "main", params: filterParams("association.main", "true")},
			{name: "unknown-filter", params: unknown},
			{name: "unknown-id", params: indexedParams("RouteTableId", "rtb-00000000")},
			{name: "malformed-id", params: indexedParams("RouteTableId", "not-an-id")},
		},
		"DescribeInternetGateways": {
			{name: "all", params: url.Values{}},
			{name: "by-id", params: indexedParams("InternetGatewayId", igwParity)},
			{name: "by-attachment", params: filterParams("attachment.vpc-id", vpcParityA)},
			{name: "unknown-filter", params: unknown},
			{name: "unknown-id", params: indexedParams("InternetGatewayId", "igw-00000000")},
			{name: "malformed-id", params: indexedParams("InternetGatewayId", "not-an-id")},
		},
		"DescribeNetworkAcls": {
			{name: "all", params: url.Values{}},
			{name: "by-id", params: indexedParams("NetworkAclId", aclParity)},
			{name: "by-default", params: filterParams("default", "true")},
			{name: "unknown-filter", params: unknown},
			{name: "unknown-id", params: indexedParams("NetworkAclId", "acl-00000000")},
			{name: "malformed-id", params: indexedParams("NetworkAclId", "not-an-id")},
		},
		"DescribeVpcPeeringConnections": {
			{name: "all", params: url.Values{}},
			{name: "by-id", params: indexedParams("VpcPeeringConnectionId", pcxParity)},
			{name: "by-status", params: filterParams("status-code", "active")},
			{name: "unknown-filter", params: unknown},
			{name: "unknown-id", params: indexedParams("VpcPeeringConnectionId", "pcx-00000000")},
			{name: "malformed-id", params: indexedParams("VpcPeeringConnectionId", "not-an-id")},
		},
		"DescribeTags": {
			{name: "all", params: url.Values{}},
			{name: "by-resource", params: filterParams("resource-id", vpcParityA)},
			{name: "by-key", params: filterParams("key", "Name")},
			{name: "unknown-filter", params: unknown},
		},
		"DescribeAddresses": {
			{name: "all", params: url.Values{}},
			{name: "by-id", params: indexedParams("AllocationId", eipallocParity)},
			{name: "by-public-ip", params: filterParams("public-ip", "203.0.113.7")},
			{name: "by-public-ip-selector", params: indexedParams("PublicIp", "203.0.113.7")},
			{name: "unknown-filter", params: unknown},
			// The allocation scope carries no Malformed code, so the
			// malformed-id row here is checking that both paths answer
			// InvalidAllocationID.NotFound rather than a code AWS never sends.
			{name: "unknown-id", params: indexedParams("AllocationId", "eipalloc-00000000")},
			{name: "malformed-id", params: indexedParams("AllocationId", "not-an-id")},
			{name: "unknown-public-ip", params: indexedParams("PublicIp", "192.0.2.55")},
			{name: "malformed-public-ip", params: indexedParams("PublicIp", "not-an-ip")},
			{name: "malformed-address-beats-unknown-allocation", params: mergeParams(
				indexedParams("AllocationId", "eipalloc-00000000"),
				indexedParams("PublicIp", "not-an-ip"))},
		},
		"DescribeNatGateways": {
			{name: "all", params: url.Values{}},
			{name: "by-id", params: indexedParams("NatGatewayId", natParity)},
			{name: "by-vpc", params: filterParams("vpc-id", vpcParityA)},
			{name: "unknown-filter", params: unknown},
			{name: "unknown-id", params: indexedParams("NatGatewayId", "nat-00000000")},
			{name: "malformed-id", params: indexedParams("NatGatewayId", "not-an-id")},
		},
		"DescribeNetworkInterfaces": {
			{name: "all", params: url.Values{}},
			{name: "by-id", params: indexedParams("NetworkInterfaceId", eniParity)},
			{name: "by-subnet", params: filterParams("subnet-id", subnetParityA)},
			{name: "unknown-filter", params: unknown},
			{name: "unknown-id", params: indexedParams("NetworkInterfaceId", "eni-00000000")},
			{name: "malformed-id", params: indexedParams("NetworkInterfaceId", "not-an-id")},
		},
		"DescribeVpnGateways": {
			{name: "all", params: url.Values{}},
			{name: "by-id", params: indexedParams("VpnGatewayId", vgwParity)},
			{name: "by-state", params: filterParams("state", "available")},
			{name: "unknown-filter", params: unknown},
			// No Malformed code documented for this resource either, so the
			// malformed row pins the NotFound answer.
			{name: "unknown-id", params: indexedParams("VpnGatewayId", "vgw-00000000")},
			{name: "malformed-id", params: indexedParams("VpnGatewayId", "not-an-id")},
		},
		"DescribeVpcEndpoints": {
			{name: "all", params: url.Values{}},
			{name: "by-id", params: indexedParams("VpcEndpointId", vpceParity)},
			{name: "by-service", params: filterParams("service-name", "com.amazonaws.*.s3")},
			{name: "unknown-filter", params: unknown},
			{name: "unknown-id", params: indexedParams("VpcEndpointId", "vpce-00000000")},
			{name: "malformed-id", params: indexedParams("VpcEndpointId", "not-an-id")},
		},
		"DescribeDhcpOptions": {
			{name: "all", params: url.Values{}},
			// dhcpOptionsFilters implements nothing, so every filter name is
			// refused — including ones AWS models.
			{name: "modelled-filter", params: filterParams("dhcp-options-id", "dopt-1")},
			{name: "unknown-filter", params: unknown},
		},
		"DescribeAccountAttributes": {
			{name: "all", params: url.Values{}},
		},
		"DescribeVpcAttribute": {
			{name: "dns-support", params: attributeParams(vpcParityA, "enableDnsSupport")},
			{name: "dns-hostnames", params: attributeParams(vpcParityA, "enableDnsHostnames")},
			{name: "unknown-vpc", params: attributeParams("vpc-nope", "enableDnsSupport")},
			{name: "missing-vpc-id", params: attributeParams("", "enableDnsSupport")},
		},
	}
}

func indexedParams(param string, values ...string) url.Values {
	p := url.Values{}
	for i, v := range values {
		p.Set(param+"."+strconv.Itoa(i+1), v)
	}
	return p
}

// mergeParams is for the one case that sends two ID selectors at once —
// DescribeAddresses is the only describe with two.
func mergeParams(sets ...url.Values) url.Values {
	out := url.Values{}
	for _, set := range sets {
		for k, vs := range set {
			for _, v := range vs {
				out.Add(k, v)
			}
		}
	}
	return out
}

func attributeParams(vpcID, attribute string) url.Values {
	p := url.Values{}
	if vpcID != "" {
		p.Set("VpcId", vpcID)
	}
	p.Set("Attribute", attribute)
	return p
}

// ── The fixture's identifiers ───────────────────────────────────────────────

// A resource a case names in a Describe*'s explicit `<Resource>Id.N` list has
// to carry an ID AWS would accept, because those lists are now held to AWS's
// shape (describe_ids.go): eight or seventeen hex characters, the two
// shortID/longID mint. A readable word in the ID would make every such row
// answer InvalidVpcID.Malformed instead of selecting anything — identically on
// both dispatch paths, so the comparison would still pass while checking
// nothing.
//
// Only resource types whose describe resolves an ID list are spelled this way.
// The rest (rtb-parity, rtbassoc-parity, key-parity, …) keep readable IDs,
// because no case names them in an ID list; when one does, its fixture moves
// here.
//
// #1847's five joined them: the allocation and the virtual private gateway are
// here even though their scopes check no shape (the EC2 reference documents no
// Malformed code for either), because a fixture that reads as an ID everywhere
// else and as prose in two places is the kind of inconsistency the next
// scope-widening trips over.
const (
	vpcParityA = "vpc-000000a0"
	vpcParityB = "vpc-000000b0"

	subnetParityA = "subnet-000000a0"
	subnetParityB = "subnet-000000b0"

	sgParityA = "sg-000000a0"
	sgParityB = "sg-000000b0"

	instanceParityRunning = "i-000000a0"
	instanceParityStopped = "i-000000b0"

	igwParity = "igw-000000a0"

	aclParity = "acl-000000a0"

	eniParity = "eni-000000a0"

	pcxParity = "pcx-000000a0"

	eipallocParity = "eipalloc-000000a0"
	eipallocOther  = "eipalloc-000000b0"

	natParity = "nat-000000a0"

	vgwParity = "vgw-000000a0"

	vpceParity = "vpce-000000a0"
)

// ── The fixture ─────────────────────────────────────────────────────────────

// seedParityFixture fills a region with two of everything the routed describes
// read, so a filter naming one of them is a filter that can be seen to work.
func seedParityFixture(t *testing.T, h *Handler) {
	t.Helper()
	ctx := context.Background()
	fail := func(what string, aerr *protocol.AWSError) {
		t.Helper()
		if aerr != nil {
			t.Fatalf("%s: %s", what, aerr.Message)
		}
	}

	fail("putVPC a", h.store.putVPC(ctx, &VPC{
		VpcID: vpcParityA, CidrBlock: "10.0.0.0/16", State: "available",
		EnableDnsSupport: true, EnableDnsHostnames: false,
	}))
	fail("putVPC b", h.store.putVPC(ctx, &VPC{
		VpcID: vpcParityB, CidrBlock: "10.1.0.0/16", State: "available",
	}))

	fail("putSubnet a", h.store.putSubnet(ctx, &Subnet{
		SubnetID: subnetParityA, VpcID: vpcParityA, CidrBlock: "10.0.1.0/24",
		AvailabilityZone: "us-east-1a", State: "available", MapPublicIpOnLaunch: true,
	}))
	fail("putSubnet b", h.store.putSubnet(ctx, &Subnet{
		SubnetID: subnetParityB, VpcID: vpcParityB, CidrBlock: "10.1.1.0/24",
		AvailabilityZone: "us-east-1b", State: "available",
	}))

	fail("putSG a", h.store.putSecurityGroup(ctx, &SecurityGroup{
		GroupID: sgParityA, GroupName: "parity-web", Description: "parity web", VpcID: vpcParityA,
		IpPermissions:       []IpPermission{{IpProtocol: "tcp", FromPort: 443, ToPort: 443, IpRanges: []IpRange{{CidrIp: "0.0.0.0/0"}}}},
		IpPermissionsEgress: []IpPermission{{IpProtocol: "-1", IpRanges: []IpRange{{CidrIp: "0.0.0.0/0"}}}},
	}))
	fail("putSG b", h.store.putSecurityGroup(ctx, &SecurityGroup{
		GroupID: sgParityB, GroupName: "parity-db", Description: "parity db", VpcID: vpcParityB,
	}))

	fail("putInstance running", h.store.putInstance(ctx, &Instance{
		InstanceID: instanceParityRunning, ImageID: "ami-12345678", InstanceType: "t3.micro",
		State: InstanceState{Code: 16, Name: "running"}, LaunchTime: "2026-01-01T00:00:00Z",
		SubnetID: subnetParityA, VpcID: vpcParityA, PrivateIPAddress: "10.0.1.10",
		Placement: Placement{AvailabilityZone: "us-east-1a"},
	}))
	fail("putInstance stopped", h.store.putInstance(ctx, &Instance{
		InstanceID: instanceParityStopped, ImageID: "ami-12345678", InstanceType: "t3.small",
		State: InstanceState{Code: 80, Name: "stopped"}, LaunchTime: "2026-01-01T00:00:00Z",
		SubnetID: subnetParityB, VpcID: vpcParityB, PrivateIPAddress: "10.1.1.10",
		Placement: Placement{AvailabilityZone: "us-east-1b"},
	}))

	fail("putKeyPair", h.store.putKeyPair(ctx, &KeyPair{
		KeyName: "parity-key", KeyFingerprint: "aa:bb:cc", KeyPairID: "key-parity",
	}))
	fail("putKeyPair other", h.store.putKeyPair(ctx, &KeyPair{
		KeyName: "other-key", KeyFingerprint: "dd:ee:ff", KeyPairID: "key-other",
	}))

	fail("putRouteTable", h.store.putRouteTable(ctx, &RouteTable{
		RouteTableID: "rtb-parity", VpcID: vpcParityA,
		Routes:       []Route{{DestinationCidrBlock: "10.0.0.0/16", GatewayID: "local", Origin: "CreateRouteTable"}},
		Associations: []RouteTableAssociation{{AssociationID: "rtbassoc-parity", RouteTableID: "rtb-parity", Main: true}},
	}))

	fail("putIGW", h.store.putInternetGateway(ctx, &InternetGateway{
		InternetGatewayID: igwParity,
		Attachments:       []IGWAttachment{{VpcID: vpcParityA, State: "available"}},
	}))
	fail("putNetworkAcl", h.store.putNetworkAcl(ctx, &NetworkAcl{NetworkAclID: aclParity, VpcID: vpcParityA, IsDefault: true}))
	fail("putIGW other", h.store.putInternetGateway(ctx, &InternetGateway{InternetGatewayID: "igw-parity-detached"}))

	fail("putPeering", h.store.putVpcPeeringConnection(ctx, &VpcPeeringConnection{
		VpcPeeringConnectionID: pcxParity,
		RequesterVpcInfo:       VpcPeeringConnectionVpcInfo{VpcID: vpcParityA, CidrBlock: "10.0.0.0/16", Region: "us-east-1"},
		AccepterVpcInfo:        VpcPeeringConnectionVpcInfo{VpcID: vpcParityB, CidrBlock: "10.1.0.0/16", Region: "us-east-1"},
		Status:                 VpcPeeringConnectionStatus{Code: "active", Message: "Active"},
	}))

	fail("putElasticIP", h.store.putElasticIP(ctx, &ElasticIP{
		AllocationID: eipallocParity, PublicIP: "203.0.113.7", Domain: "vpc",
	}))
	fail("putElasticIP other", h.store.putElasticIP(ctx, &ElasticIP{
		AllocationID: eipallocOther, PublicIP: "203.0.113.8", Domain: "vpc",
	}))

	fail("putNatGateway", h.store.putNatGateway(ctx, &NatGateway{
		NatGatewayID: natParity, SubnetID: subnetParityA, VpcID: vpcParityA,
		State: "available", CreateTime: "2026-01-01T00:00:00Z",
		AllocationID: eipallocParity, PublicIP: "203.0.113.7", PrivateIP: "10.0.1.20",
	}))

	fail("putENI", h.store.putNetworkInterface(ctx, &NetworkInterface{
		NetworkInterfaceID: eniParity, SubnetID: subnetParityA, VpcID: vpcParityA,
		AvailabilityZone: "us-east-1a", Description: "parity", PrivateIPAddress: "10.0.1.30",
		Status: "available", MacAddress: "02:aa:bb:cc:dd:ee",
	}))

	fail("putVpnGateway", h.store.putVpnGateway(ctx, &VpnGateway{
		VpnGatewayID: vgwParity, State: "available", Type: "ipsec.1",
		AvailabilityZone: "us-east-1a", AmazonSideAsn: 64512,
		Attachments: []VpnGatewayAttachment{{VpcID: vpcParityA, State: "attached"}},
	}))

	fail("putVpcEndpoint", h.store.putVpcEndpoint(ctx, &VpcEndpoint{
		VpcEndpointID: vpceParity, VpcID: vpcParityA,
		ServiceName: "com.amazonaws.us-east-1.s3", State: "available", VpcEndpointType: "Gateway",
	}))

	// The region's default VPC is seeded on first read by DescribeVpcs and
	// DescribeSubnets. Seeding it here instead means both runs of a request see
	// the same one, identifiers included.
	h.ensureDefaultVPCQuietly(ctx)

	fail("tag vpc a", h.putResourceTags(ctx, vpcParityA, []Tag{{Key: "Name", Value: "parity-a"}}))
	fail("tag vpc b", h.putResourceTags(ctx, vpcParityB, []Tag{{Key: "Name", Value: "other-b"}}))
	fail("tag instance", h.putResourceTags(ctx, instanceParityRunning, []Tag{{Key: "Role", Value: "web"}}))
	fail("tag subnet", h.putResourceTags(ctx, subnetParityA, []Tag{{Key: "Tier", Value: "public"}}))
}

// ── The comparison ──────────────────────────────────────────────────────────

// perCallIDs are the identifiers a describe mints fresh on every call, which
// therefore differ between two runs of the same request without either being
// wrong. Both are fabricated rather than stored: DescribeInstances' reservation
// ID and DescribeDhcpOptions' option-set ID.
var perCallIDs = regexp.MustCompile(`(r|dopt)-[0-9a-f]{8}`)

// stable removes what differs between any two calls, leaving what a divergence
// would show up in. The request ID is already pinned by driving both paths with
// the same request context.
func stable(body string) string {
	return perCallIDs.ReplaceAllString(body, "$1-XXXXXXXX")
}

// answerBoth puts one request to both dispatch paths against one seeded region
// and returns (legacy, typed) as status plus body.
//
// One handler rather than two, because two would disagree on the identifiers
// the default-VPC seeding mints — they are random per handler — and masking
// those would blind the comparison to exactly the field a describe is most
// likely to get wrong. A routed describe is read-only apart from that seeding,
// and seedParityFixture does the seeding up front, so the second run sees the
// state the first one did.
func answerBoth(t *testing.T, action string, params url.Values) (legacy, typed string) {
	t.Helper()

	h := defaultVPCHandler(t)
	seedParityFixture(t, h)

	run := func(useTyped bool) string {
		p := url.Values{}
		for k, vs := range params {
			for _, v := range vs {
				p.Add(k, v)
			}
		}
		p.Set("Action", action)
		p.Set("Version", "2016-11-15")

		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(p.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r = r.WithContext(protocol.ContextWithRequestID(r.Context(), "parity-request-id"))
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm: %v", err)
		}
		w := httptest.NewRecorder()

		if useTyped {
			operation, ok := h.typedOp[action]
			if !ok {
				t.Fatalf("no typed operation %s", action)
			}
			operation.Invoke(w, r, ec2ErrorCodec{Codec: codec.QueryXML})
		} else {
			handler, ok := h.ops[action]
			if !ok {
				t.Fatalf("no legacy handler %s", action)
			}
			handler(w, r)
		}
		return strconv.Itoa(w.Code) + "\n" + stable(w.Body.String())
	}

	return run(false), run(true)
}

// TestTypedParity is the gate every operation in ec2TypedOps passed to get
// there: the same request, put to both dispatch paths against the same state,
// answers with the same bytes.
func TestTypedParity(t *testing.T) {
	cases := parityCases()
	actions := make([]string, 0, len(cases))
	for action := range cases {
		actions = append(actions, action)
	}
	sort.Strings(actions)

	for _, action := range actions {
		t.Run(action, func(t *testing.T) {
			for _, c := range cases[action] {
				t.Run(c.name, func(t *testing.T) {
					legacy, typed := answerBoth(t, action, c.params)
					if legacy != typed {
						t.Errorf("the two dispatch paths disagree.\nlegacy:\n%s\n\ntyped:\n%s", legacy, typed)
					}
				})
			}
		})
	}
}

// An operation routed to the typed path with no parity row is an operation
// nobody checked — which is the state #754 records, arrived at one unnoticed
// registration at a time.
//
// This covers only the Describe* half of the ledger — answerBoth's "put the
// same request to both dispatch paths, in sequence, against one handler"
// shape is only sound for a read. Wave 2's mutations get their own table
// (mutationCases, typed_parity_mutations_dev_test.go) and their own coverage
// check (TestTypedParityMutations_coversEveryRoutedMutation), because running
// a create or delete twice against the same store answers a different
// question than running it once each against two.
func TestTypedParity_coversEveryRoutedOp(t *testing.T) {
	cases := parityCases()
	for action := range ec2TypedOps {
		if _, isMutation := mutationCases()[action]; isMutation {
			continue
		}
		rows, ok := cases[action]
		if !ok || len(rows) == 0 {
			t.Errorf("%s is routed to the typed registry with no row in parityCases", action)
		}
	}
	for action := range cases {
		if !ec2TypedOps[action] {
			t.Errorf("parityCases has a row for %s, which is not routed — drop the row or route the operation", action)
		}
	}
}

// Every operation that resolves an explicit ID list is checked both ways it
// can refuse one.
//
// #1708's two codes are easy to lose in the same way #1032's filter rule was:
// the wrong one still answers 400, and both dispatch paths still agree,
// because there is one shared body. What a missing row costs is the *content*
// — the code and the message a client matches on — going unchecked on the
// operation whose casing is the odd one out.
func TestTypedParity_everyResolvedIDListIsCheckedBothWays(t *testing.T) {
	cases := parityCases()
	for action := range describeIDScopes {
		unknown, malformed := false, false
		for _, row := range cases[action] {
			switch row.name {
			case "unknown-id":
				unknown = true
			case "malformed-id":
				malformed = true
			}
		}
		if !unknown {
			t.Errorf("%s resolves an ID list but has no parity row naming an ID the region does not hold", action)
		}
		if !malformed {
			t.Errorf("%s resolves an ID list but has no parity row naming a malformed ID", action)
		}
	}
}

// Every routed operation that declares a filterSpec is checked with a filter
// name it does not implement, because #1032's rule is the one most easily lost
// in a decode change: an ignored filter answers 200 with the wrong set rather
// than failing.
func TestTypedParity_everyFilteredOpIsCheckedWithAnUnknownFilter(t *testing.T) {
	for action, rows := range parityCases() {
		if _, declared := supportedFilters[action]; !declared {
			continue
		}
		found := false
		for _, row := range rows {
			if row.params.Get("Filter.1.Name") == "not-a-filter" {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s declares a filterSpec but has no parity row sending an unrecognised filter", action)
		}
	}
}
