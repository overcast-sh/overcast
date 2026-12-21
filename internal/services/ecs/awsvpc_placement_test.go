package ecs

// awsvpc_placement_test.go — what an awsvpc task is allowed to reach.
//
// Naming a subnet places the task in that VPC and, since enforcement, takes
// away everything outside it. `assignPublicIp: ENABLED` is the way back, and it
// is AWS's own field rather than an Overcast one: a task that needs it here
// needs it deployed too.

import (
	"context"
	"testing"

	"go.uber.org/zap"

	"github.com/overcast-sh/overcast/internal/protocol"
	"github.com/overcast-sh/overcast/internal/serviceutil"
)

// stubVPCResolver places every subnet in one launchable VPC, so these cases
// turn on the network configuration rather than on EC2 state.
type stubVPCResolver struct{ networkID string }

func (s stubVPCResolver) VpcIDForSubnet(context.Context, string) string   { return "vpc-abc" }
func (s stubVPCResolver) VPCNetworkStatus(context.Context, string) string { return "ok" }
func (s stubVPCResolver) DockerNetworkForVpc(context.Context, string) string {
	return s.networkID
}
func (s stubVPCResolver) AllocatePrivateIPForSubnet(context.Context, string) string {
	return "10.0.1.5"
}

func placementHandler(t *testing.T) *Handler {
	t.Helper()
	h := &Handler{log: serviceutil.NewServiceLogger(zap.NewNop(), "ecs")}
	h.vpcResolver = stubVPCResolver{networkID: testVPCNetworkID}
	return h
}

func awsvpcConfig(assignPublicIP string) *NetworkConfiguration {
	return &NetworkConfiguration{
		AwsvpcConfiguration: &AwsvpcConfiguration{
			Subnets:        []string{"subnet-1"},
			AssignPublicIp: assignPublicIP,
		},
	}
}

func TestResolveAwsvpcPlacement_assignPublicIP(t *testing.T) {
	cases := map[string]struct {
		value string
		want  bool
	}{
		"ENABLED opts out of the restriction":     {value: "ENABLED", want: true},
		"DISABLED stays in the VPC":               {value: "DISABLED", want: false},
		"unset stays in the VPC":                  {value: "", want: false},
		"the value is matched case-insensitively": {value: "enabled", want: true},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := placementHandler(t)

			got, aerr := h.resolveAwsvpcPlacement(context.Background(), awsvpcConfig(tc.value), "RunTask")
			if aerr != nil {
				t.Fatalf("resolveAwsvpcPlacement: %s", aerr.Message)
			}
			if got.assignPublicIP != tc.want {
				t.Fatalf("assignPublicIP = %v, want %v", got.assignPublicIP, tc.want)
			}
			// The VPC placement itself is unaffected either way — the flag adds
			// the default plane back, it does not move the task out of its VPC.
			if got.networkID != testVPCNetworkID {
				t.Fatalf("networkID = %q, want the VPC network", got.networkID)
			}
		})
	}
}

// A task with no network configuration is not in a VPC at all, so there is
// nothing for the flag to opt out of.
func TestResolveAwsvpcPlacement_noNetworkConfiguration(t *testing.T) {
	h := placementHandler(t)

	got, aerr := h.resolveAwsvpcPlacement(context.Background(), nil, "RunTask")
	if aerr != nil {
		t.Fatalf("resolveAwsvpcPlacement: %s", aerr.Message)
	}
	if got.networkID != "" || got.assignPublicIP {
		t.Fatalf("placement = %#v, want the zero placement", got)
	}
}

// statusVPCResolver reports one network status for every VPC, so the cases
// below turn on that status and on whether a container runtime is attached.
type statusVPCResolver struct{ status string }

func (s statusVPCResolver) VpcIDForSubnet(context.Context, string) string   { return "vpc-abc" }
func (s statusVPCResolver) VPCNetworkStatus(context.Context, string) string { return s.status }
func (s statusVPCResolver) DockerNetworkForVpc(context.Context, string) string {
	return ""
}
func (s statusVPCResolver) AllocatePrivateIPForSubnet(context.Context, string) string {
	return "10.0.1.5"
}

// An unbacked VPC has no Docker network, so it only matters when a container
// has to join one. Without a runtime a task is metadata, and a service that
// is only being created launches nothing yet.
func TestAwsvpcPlacement_unbackedVPC(t *testing.T) {
	cases := map[string]struct {
		dockerReady bool
		check       func(h *Handler) *protocol.AWSError
		wantErr     bool
	}{
		"a task without a container runtime is metadata only": {
			check: func(h *Handler) *protocol.AWSError {
				_, aerr := h.resolveAwsvpcPlacement(context.Background(), awsvpcConfig("ENABLED"), "awsvpc tasks")
				return aerr
			},
		},
		"a task with a container runtime has nowhere to start": {
			dockerReady: true,
			check: func(h *Handler) *protocol.AWSError {
				_, aerr := h.resolveAwsvpcPlacement(context.Background(), awsvpcConfig("ENABLED"), "awsvpc tasks")
				return aerr
			},
			wantErr: true,
		},
		"creating a service starts nothing, even with a runtime": {
			dockerReady: true,
			check: func(h *Handler) *protocol.AWSError {
				return h.validateAwsvpcPlacement(context.Background(), awsvpcConfig("ENABLED"), "awsvpc services")
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := &Handler{log: serviceutil.NewServiceLogger(zap.NewNop(), "ecs")}
			h.vpcResolver = statusVPCResolver{status: "unbacked"}
			h.dockerReady.Store(tc.dockerReady)

			aerr := tc.check(h)
			if tc.wantErr != (aerr != nil) {
				t.Fatalf("error = %v, want error %v", aerr, tc.wantErr)
			}
		})
	}
}

// A strict-mode CIDR collision is a configuration fault that no runtime
// changes, so it still refuses the service.
func TestAwsvpcPlacement_conflictingVPCStillRejected(t *testing.T) {
	h := &Handler{log: serviceutil.NewServiceLogger(zap.NewNop(), "ecs")}
	h.vpcResolver = statusVPCResolver{status: "conflict"}

	if aerr := h.validateAwsvpcPlacement(context.Background(), awsvpcConfig("ENABLED"), "awsvpc services"); aerr == nil {
		t.Fatal("a conflicting VPC was accepted")
	}
}
