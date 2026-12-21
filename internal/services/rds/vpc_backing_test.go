package rds

// vpc_backing_test.go — what a VPC's network status means for CreateDBInstance.
//
// An unbacked VPC has no Docker network, which only matters when an engine
// container is about to join it. A conflicting VPC is a configuration fault
// (strict mode collided two CIDRs), so it is refused whether or not Docker runs.

import (
	"context"
	"testing"

	"go.uber.org/zap"

	"github.com/overcast-sh/overcast/internal/docker"
)

type fixedStatusResolver struct {
	placementResolver
	status string
}

func (r fixedStatusResolver) VPCNetworkStatus(context.Context, string) string { return r.status }

func TestCreateDBInstance_vpcNetworkStatus(t *testing.T) {
	tests := []struct {
		name        string
		status      string
		dockerReady bool
		wantFault   bool
	}{
		{"unbacked is refused while Docker runs", "unbacked", true, true},
		{"unbacked is accepted without Docker", "unbacked", false, false},
		{"conflict is refused while Docker runs", "conflict", true, true},
		{"conflict is refused without Docker", "conflict", false, true},
		{"ok is accepted while Docker runs", "ok", true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Given: a subnet group in a VPC with the status under test.
			h := auroraHandler(t)
			ctx := context.Background()
			h.dockerReady.Store(tc.dockerReady)
			if tc.dockerReady {
				// A created instance launches its container in the background.
				// Point Docker at a closed port so that launch fails fast
				// instead of dereferencing a nil client, and wait for it so
				// it cannot outlive the test.
				h.docker = docker.NewClient("tcp://127.0.0.1:1", zap.NewNop())
				h.puller = docker.NewImagePuller(h.docker)
				t.Cleanup(h.dockerWg.Wait)
			}
			h.vpcResolver = fixedStatusResolver{
				placementResolver: placementResolver{vpcID: "vpc-0abc", network: "net-vpc-0abc"},
				status:            tc.status,
			}
			if aerr := h.store.putDBSubnetGroup(ctx, &DBSubnetGroup{DBSubnetGroupName: "db-subnets", VpcId: "vpc-0abc"}); aerr != nil {
				t.Fatalf("putDBSubnetGroup: %s", aerr.Message)
			}

			// When: an instance is created in it.
			_, aerr := h.createDBInstanceTyped(ctx, &createDBInstanceReq{
				DBInstanceIdentifier: "orders",
				Engine:               "postgres",
				DBSubnetGroupName:    "db-subnets",
				MasterUsername:       "admin",
				MasterUserPassword:   "secret-pass-1",
				AllocatedStorage:     20,
				DBInstanceClass:      "db.t3.micro",
			})

			// Then: only a fault the status warrants is returned.
			if tc.wantFault {
				if aerr == nil || aerr.Code != "InvalidVPCNetworkStateFault" {
					t.Fatalf("got %v, want InvalidVPCNetworkStateFault", aerr)
				}
				return
			}
			if aerr != nil {
				t.Fatalf("createDBInstanceTyped: %s", aerr.Message)
			}
		})
	}
}
