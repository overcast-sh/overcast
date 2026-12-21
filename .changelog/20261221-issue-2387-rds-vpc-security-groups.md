* [rds] `DescribeDBInstances` returns `VpcSecurityGroups` for groups set on create or modify (#2387)
  `VpcSecurityGroupIds` from `CreateDBInstance`, `ModifyDBInstance` and CloudFormation are stored and
  returned with status `active`, so Terraform's `aws_db_instance.vpc_security_group_ids` no longer
  produces a diff on the plan after apply.
