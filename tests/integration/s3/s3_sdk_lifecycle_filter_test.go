package s3_test

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/overcast-sh/overcast/tests/helpers"
)

// GetBucketLifecycleConfiguration returns each rule's filter as it was sent
// (#2370). The Terraform provider waits after Put until the rule it sent
// deep-equals the rule it reads, so a filter that comes back with its empty
// Prefix dropped never settles and the apply times out.
func TestSDKGetBucketLifecycleConfiguration_echoesTheFilterAsSent(t *testing.T) {
	tests := []struct {
		name   string
		filter *s3types.LifecycleRuleFilter
		// wantPrefix is the Prefix the returned filter must carry; nil means the
		// element must be absent.
		wantPrefix *string
	}{
		{"empty Prefix inside Filter", &s3types.LifecycleRuleFilter{Prefix: aws.String("")}, aws.String("")},
		{"Filter with no members", &s3types.LifecycleRuleFilter{}, nil},
		{"Filter with a Prefix", &s3types.LifecycleRuleFilter{Prefix: aws.String("logs/")}, aws.String("logs/")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Given: a rule whose filter has the shape under test
			srv := helpers.NewTestServer(t)
			client := s3Client(t, srv)
			ctx := context.Background()
			const bucket = "lc-filter-echo"
			if _, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)}); err != nil {
				t.Fatalf("CreateBucket: %v", err)
			}
			_, err := client.PutBucketLifecycleConfiguration(ctx, &s3.PutBucketLifecycleConfigurationInput{
				Bucket: aws.String(bucket),
				LifecycleConfiguration: &s3types.BucketLifecycleConfiguration{Rules: []s3types.LifecycleRule{{
					ID:     aws.String("expire-noncurrent"),
					Status: s3types.ExpirationStatusEnabled,
					Filter: tc.filter,
					NoncurrentVersionExpiration: &s3types.NoncurrentVersionExpiration{
						NoncurrentDays: aws.Int32(30),
					},
				}}},
			})
			if err != nil {
				t.Fatalf("PutBucketLifecycleConfiguration: %v", err)
			}

			// When: the configuration is read back
			out, err := client.GetBucketLifecycleConfiguration(ctx, &s3.GetBucketLifecycleConfigurationInput{Bucket: aws.String(bucket)})
			if err != nil {
				t.Fatalf("GetBucketLifecycleConfiguration: %v", err)
			}

			// Then: the filter carries the Prefix it was sent with, empty included
			if len(out.Rules) != 1 || out.Rules[0].Filter == nil {
				t.Fatalf("Rules = %+v, want one rule with a Filter", out.Rules)
			}
			got := out.Rules[0].Filter.Prefix
			switch {
			case tc.wantPrefix == nil && got != nil:
				t.Errorf("Filter.Prefix = %q, want it absent", *got)
			case tc.wantPrefix != nil && got == nil:
				t.Errorf("Filter.Prefix is absent, want %q", *tc.wantPrefix)
			case tc.wantPrefix != nil && *got != *tc.wantPrefix:
				t.Errorf("Filter.Prefix = %q, want %q", *got, *tc.wantPrefix)
			}
		})
	}
}
