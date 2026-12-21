package s3_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithy "github.com/aws/smithy-go"

	"github.com/overcast-sh/overcast/tests/helpers"
)

// Terraform's aws_s3_bucket refreshes a bucket with these reads and fails the
// resource on a 501 (#2356). A bucket nobody configured answers each with an
// empty document or the not-found error AWS gives for it.

func TestSDKBucketReads_unconfiguredBucketAnswersLikeAWS(t *testing.T) {
	srv := helpers.NewTestServer(t)
	client := s3Client(t, srv)
	ctx := context.Background()
	bucket := aws.String("tf-reads")
	if _, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: bucket}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	acl, err := client.GetBucketAcl(ctx, &s3.GetBucketAclInput{Bucket: bucket})
	if err != nil {
		t.Fatalf("GetBucketAcl: %v", err)
	}
	if acl.Owner == nil || aws.ToString(acl.Owner.ID) == "" {
		t.Fatalf("GetBucketAcl owner = %+v, want an owner id", acl.Owner)
	}
	if len(acl.Grants) != 1 || acl.Grants[0].Permission != types.PermissionFullControl ||
		acl.Grants[0].Grantee == nil || acl.Grants[0].Grantee.Type != types.TypeCanonicalUser ||
		aws.ToString(acl.Grants[0].Grantee.ID) != aws.ToString(acl.Owner.ID) {
		t.Fatalf("GetBucketAcl grants = %+v, want the owner with FULL_CONTROL", acl.Grants)
	}

	accel, err := client.GetBucketAccelerateConfiguration(ctx, &s3.GetBucketAccelerateConfigurationInput{Bucket: bucket})
	if err != nil {
		t.Fatalf("GetBucketAccelerateConfiguration: %v", err)
	}
	if accel.Status != "" {
		t.Fatalf("accelerate status = %q, want none", accel.Status)
	}

	pay, err := client.GetBucketRequestPayment(ctx, &s3.GetBucketRequestPaymentInput{Bucket: bucket})
	if err != nil {
		t.Fatalf("GetBucketRequestPayment: %v", err)
	}
	if pay.Payer != types.PayerBucketOwner {
		t.Fatalf("payer = %q, want BucketOwner", pay.Payer)
	}

	logging, err := client.GetBucketLogging(ctx, &s3.GetBucketLoggingInput{Bucket: bucket})
	if err != nil {
		t.Fatalf("GetBucketLogging: %v", err)
	}
	if logging.LoggingEnabled != nil {
		t.Fatalf("logging = %+v, want none", logging.LoggingEnabled)
	}

	for name, call := range map[string]func() error{
		"GetBucketReplication": func() error {
			_, err := client.GetBucketReplication(ctx, &s3.GetBucketReplicationInput{Bucket: bucket})
			return err
		},
		"GetObjectLockConfiguration": func() error {
			_, err := client.GetObjectLockConfiguration(ctx, &s3.GetObjectLockConfigurationInput{Bucket: bucket})
			return err
		},
		"GetBucketOwnershipControls": func() error {
			_, err := client.GetBucketOwnershipControls(ctx, &s3.GetBucketOwnershipControlsInput{Bucket: bucket})
			return err
		},
		"GetPublicAccessBlock": func() error {
			_, err := client.GetPublicAccessBlock(ctx, &s3.GetPublicAccessBlockInput{Bucket: bucket})
			return err
		},
	} {
		want := map[string]string{
			"GetBucketReplication":       "ReplicationConfigurationNotFoundError",
			"GetObjectLockConfiguration": "ObjectLockConfigurationNotFoundError",
			"GetBucketOwnershipControls": "OwnershipControlsNotFoundError",
			"GetPublicAccessBlock":       "NoSuchPublicAccessBlockConfiguration",
		}[name]
		err := call()
		var apiErr smithy.APIError
		if !errors.As(err, &apiErr) || apiErr.ErrorCode() != want {
			t.Errorf("%s error = %v, want code %s", name, err, want)
		}
	}
}

func TestBucketReads_missingBucketIsNoSuchBucket(t *testing.T) {
	srv := helpers.NewTestServer(t)
	for _, q := range []string{"acl", "accelerate", "requestPayment", "logging", "replication", "object-lock", "ownershipControls", "publicAccessBlock"} {
		resp, err := http.DefaultClient.Do(get(srv, "/no-such-bucket?"+q))
		if err != nil {
			t.Fatalf("GET ?%s: %v", q, err)
		}
		helpers.AssertStatus(t, resp, http.StatusNotFound)
		assertS3ErrorCode(t, resp, "NoSuchBucket")
		resp.Body.Close()
	}
}

// The reads that already worked keep AWS's shape for a bucket nobody
// configured, because the same refresh issues them.
func TestBucketReads_otherConfigurationReadsOnAnEmptyBucket(t *testing.T) {
	srv := helpers.NewTestServer(t)
	createBucket(t, srv, "tf-other-reads")
	for query, code := range map[string]string{
		"versioning": "",
		"encryption": "",
		"cors":       "NoSuchCORSConfiguration",
		"website":    "NoSuchWebsiteConfiguration",
		"lifecycle":  "NoSuchLifecycleConfiguration",
		"tagging":    "NoSuchTagSet",
		"policy":     "NoSuchBucketPolicy",
	} {
		resp, err := http.DefaultClient.Do(get(srv, "/tf-other-reads?"+query))
		if err != nil {
			t.Fatalf("GET ?%s: %v", query, err)
		}
		if code == "" {
			helpers.AssertStatus(t, resp, http.StatusOK)
		} else {
			helpers.AssertStatus(t, resp, http.StatusNotFound)
			assertS3ErrorCode(t, resp, code)
		}
		resp.Body.Close()
	}
}
