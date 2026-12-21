* [s3] `CreateBucket` stores the tags sent in `CreateBucketConfiguration.Tags` (#2403).
  `GetBucketTagging` returns them, so a Terraform `aws_s3_bucket` with `default_tags` no longer plans a `tags_all` change after apply.
