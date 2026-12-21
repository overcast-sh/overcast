* [athena] Athena now serves the restJson1 protocol current AWS SDKs and the AWS CLI use, alongside awsJson1.1 (#2365).
  `aws athena list-engine-versions` and boto3 1.44.17 or later no longer get a 404 `NoSuchBucket`; every operation Athena supports answers at its modeled path.
  requests must be signed for `athena`: an unsigned or S3-signed request to `/workgroups` or `/named-queries` still reaches an S3 bucket of that name.
