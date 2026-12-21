* [ec2] `DescribeVpcAttribute` answers `enableNetworkAddressUsageMetrics`, so Terraform's `aws_vpc` no longer waits on it forever (#2355).
  Every VPC now has a default network ACL and default security group, and `DescribeNetworkAcls` and `DescribeSecurityGroupRules` are implemented.
