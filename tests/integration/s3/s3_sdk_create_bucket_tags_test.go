package s3_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/overcast-sh/overcast/tests/helpers"
)

// CreateBucket stores CreateBucketConfiguration.Tags (#2403). The Terraform
// AWS provider sends its default_tags this way and never calls
// PutBucketTagging, so a bucket created without them plans a tags_all change
// after every apply.
func TestSDKCreateBucket_storesTheTagsSentInTheConfiguration(t *testing.T) {
	// Given: a CreateBucket request that carries two tags
	srv := helpers.NewTestServer(t)
	client := s3Client(t, srv)
	ctx := context.Background()
	const bucket = "create-with-tags"
	_, err := client.CreateBucket(ctx, &s3.CreateBucketInput{
		Bucket: aws.String(bucket),
		CreateBucketConfiguration: &s3types.CreateBucketConfiguration{
			Tags: []s3types.Tag{
				{Key: aws.String("Project"), Value: aws.String("lockstay")},
				{Key: aws.String("Stack"), Value: aws.String("prealpha")},
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	// When: the bucket's tags are read back
	out, err := client.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{Bucket: aws.String(bucket)})
	if err != nil {
		t.Fatalf("GetBucketTagging: %v", err)
	}

	// Then: both tags are returned
	got := map[string]string{}
	for _, tag := range out.TagSet {
		got[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
	}
	if len(got) != 2 || got["Project"] != "lockstay" || got["Stack"] != "prealpha" {
		t.Fatalf("TagSet = %v, want Project=lockstay and Stack=prealpha", got)
	}
}

func TestSDKCreateBucket_withoutTagsLeavesNoTagSet(t *testing.T) {
	// Given: a bucket created with no tags
	srv := helpers.NewTestServer(t)
	client := s3Client(t, srv)
	ctx := context.Background()
	const bucket = "create-without-tags"
	if _, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	// When: its tags are read
	_, err := client.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{Bucket: aws.String(bucket)})

	// Then: S3 answers NoSuchTagSet, as it does for any untagged bucket
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "NoSuchTagSet" {
		t.Fatalf("GetBucketTagging error = %v, want NoSuchTagSet", err)
	}
}

func TestSDKCreateBucket_rejectsADuplicateTagKeyAndCreatesNothing(t *testing.T) {
	// Given: a CreateBucket request that repeats a tag key
	srv := helpers.NewTestServer(t)
	client := s3Client(t, srv)
	ctx := context.Background()
	const bucket = "create-dup-tags"

	// When: the bucket is created
	_, err := client.CreateBucket(ctx, &s3.CreateBucketInput{
		Bucket: aws.String(bucket),
		CreateBucketConfiguration: &s3types.CreateBucketConfiguration{
			Tags: []s3types.Tag{
				{Key: aws.String("a"), Value: aws.String("1")},
				{Key: aws.String("a"), Value: aws.String("2")},
			},
		},
	})

	// Then: the tag set is rejected as PutBucketTagging rejects it, and no bucket exists
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "InvalidTag" {
		t.Fatalf("CreateBucket error = %v, want InvalidTag", err)
	}
	if _, err := client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(bucket)}); err == nil {
		t.Fatal("HeadBucket succeeded; a rejected CreateBucket must not leave a bucket behind")
	}
}

// A CreateBucketConfiguration that carries only a LocationConstraint, as the
// SDKs send for a bucket outside us-east-1, creates the bucket.
func TestSDKCreateBucket_locationConstraintOnlyConfigurationSucceeds(t *testing.T) {
	// Given: a CreateBucket request whose configuration names only a region
	srv := helpers.NewTestServer(t)
	client := s3Client(t, srv)

	// When: the bucket is created
	_, err := client.CreateBucket(context.Background(), &s3.CreateBucketInput{
		Bucket: aws.String("create-with-location"),
		CreateBucketConfiguration: &s3types.CreateBucketConfiguration{
			LocationConstraint: s3types.BucketLocationConstraintUsWest2,
		},
	})

	// Then: it succeeds and the bucket has no tag set
	if err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if _, err := client.GetBucketTagging(context.Background(), &s3.GetBucketTaggingInput{Bucket: aws.String("create-with-location")}); err == nil {
		t.Fatal("GetBucketTagging succeeded for an untagged bucket")
	}
}
