* [ec2] Terraform can apply and destroy VPC, gateway and security group resources without plan drift.
  `DescribeVpcs` no longer adds an `overcast:network-status` tag; internet gateway attachments report `available`.
  `DescribeNetworkInterfaces` takes the `group-id` filter; a duplicate group name in a VPC answers `InvalidGroup.Duplicate`.
  `AuthorizeSecurityGroupIngress/Egress` return `securityGroupRuleSet`; the Revoke calls take `SecurityGroupRuleId.N`.
* [s3] The public access block calls store the four settings, and the bucket owner is a 64-hex canonical id.
