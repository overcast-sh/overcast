* [s3] Bucket reads Terraform's `aws_s3_bucket` makes no longer return `501`, so applying a bucket completes (#2356).
  `GetBucketAcl`, `GetBucketAccelerateConfiguration`, `GetBucketRequestPayment` and `GetBucketLogging` answer as for a new bucket.
  `GetBucketReplication`, `GetObjectLockConfiguration`, `GetBucketOwnershipControls` and `GetPublicAccessBlock` answer AWS's 404 for no configuration.
