---
title: "Scheduler — Amazon EventBridge Scheduler"
description: "Quick start, the expressions, the eight target types and universal `aws-sdk:` targets the engine fires, target parameters, retries and dead-lettering, and why an unfirable target is refused at create time."
section: "Service Reference"
tags:
  - docs
  - eventbridge
  - scheduler
  - services
---

# Scheduler — Amazon EventBridge Scheduler

Schedules and groups, with a clock-driven engine that fires them into the same
eight target types EventBridge rules reach, and into any API action of a service
Overcast emulates through a universal target.

**Status:** ⚠️ Partial

## Quick start

```bash
export AWS_ENDPOINT_URL=http://localhost:4566

QUEUE=$(aws sqs create-queue --queue-name jobs --query QueueUrl --output text)
ARN=$(aws sqs get-queue-attributes --queue-url "$QUEUE" \
  --attribute-names QueueArn --query Attributes.QueueArn --output text)

aws scheduler create-schedule --name tick \
  --schedule-expression 'rate(1 minute)' \
  --flexible-time-window Mode=OFF \
  --target "Arn=$ARN,RoleArn=arn:aws:iam::000000000000:role/scheduler"

aws sqs receive-message --queue-url "$QUEUE" --wait-time-seconds 20
```

Any credentials work; with none configured, run `eval "$(overcast env)"` first
— see [Using AWS SDKs and CLI](../sdk-cli.md#credentials).

## What works

| Area | Behaviour |
| --- | --- |
| Schedules and groups | Full CRUD and tagging. `default` is auto-seeded and cannot be deleted; deleting a group deletes the schedules in it, as AWS does. |
| Expressions | `rate(...)`, `at(...)` and AWS's six-field `cron(...)` — the same parser [EventBridge rules](./eventbridge.md#gotchas) use, down to the refusal of the five-field Unix form. An `at(...)` schedule fires once; `ActionAfterCompletion` `DELETE` then removes it and `NONE` (the default) keeps it. |
| Engine | A 1-second ticker hands each due schedule to a pool of delivery workers, so a slow or retrying target delays only its own schedule. A schedule is never in flight twice, so its firings stay in order. |
| Targets | Lambda, SQS, SNS, Step Functions, Kinesis, Firehose, ECS `RunTask` and EventBridge event buses — through the same dispatcher EventBridge rules and Pipes use, so a target ARN behaves identically wherever it is used. |
| Universal targets | `arn:aws:scheduler:::aws-sdk:<service>:<action>` calls the action in-process with `Target.Input` as its parameters, for example `aws-sdk:rds:stopDBInstance` with `{"DBInstanceIdentifier":"db"}` or `aws-sdk:ecs:updateService` with `{"Cluster":"c","Service":"s","DesiredCount":0}`. The call runs over the service's own protocol, through the dispatcher Step Functions `aws-sdk:` integrations use. A service Overcast does not emulate and an event-stream action are refused at create. An action the emulated service has not implemented is accepted, and fails when the schedule fires. |
| Target parameters | `SqsParameters.MessageGroupId`, `KinesisParameters.PartitionKey`, `EventBridgeParameters` (`Source`, `DetailType`), and `EcsParameters` (`TaskDefinitionArn`, `TaskCount`, `LaunchType`, `PlatformVersion`, `Group`, `NetworkConfiguration`). |
| Payload | `Target.Input` is delivered verbatim; a target with none receives a generated `{"source":"aws.scheduler","time":…,"id":…}` envelope. |
| Retries | `RetryPolicy.MaximumRetryAttempts` and `MaximumEventAgeInSeconds`, with a `DeadLetterConfig` SQS queue after the final failed attempt. An explicit `MaximumRetryAttempts` of `0` is stored and returned as set. |
| Pagination | `MaxResults` (1–100) and `NextToken` on both list operations; `NamePrefix` and `State` filters on `ListSchedules`. |

## Differences from AWS

| Area                         | On AWS                                                 | Overcast                                                                                                        |
| ---------------------------- | ------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------- |
| Target types                 | ~270, via templated and universal (`aws-sdk:`) targets | Eight templated types, and universal targets for services Overcast emulates, validated at `CreateSchedule`/`UpdateSchedule` |
| Universal target parameters  | `Input` names the action's members in PascalCase       | Stricter. A member the action does not take, or an `Input` that is not a JSON object, is refused at create; AWS accepts any name at create and fails when the schedule runs |
| Retries                      | Up to 185 attempts with backoff                        | Back to back, no backoff, capped at 6 total attempts. No `RetryPolicy` means **one** attempt                    |
| `FlexibleTimeWindow`         | Jittered across the window                             | Stored and returned; a schedule always fires at its exact due tick                                              |
| `ScheduleExpressionTimezone` | Evaluated in the named zone                            | Stored and returned; expressions evaluate against the emulator's clock                                          |
| `KmsKeyArn`                  | Encrypted                                              | An association only; schedule data is held in plaintext                                                         |
| List responses               | `ScheduleSummary` / `ScheduleGroupSummary`             | Return the full stored object rather than AWS's summary shape — a superset, so an SDK deserialises it unchanged |

A target type Overcast cannot fire is **rejected at create and update** with a
`ValidationException` — a universal target included, when its service is not
emulated or its action is not an AWS action (the action starts with a lower-case
letter: `stopDBInstance`, not `StopDBInstance`) — rather than accepted and dropped at fire time — as are an
ECS target without `EcsParameters.TaskDefinitionArn` and an event-bus target
without `EventBridgeParameters`. An expression the engine cannot evaluate is
refused the same way. Nothing is stored that would read correctly in
`GetSchedule` and never fire.

## Gotchas

> [!WARNING]
> **`UpdateSchedule` replaces, as AWS's does.** The request carries the whole
> schedule, so any optional member you omit — `Description`,
> `ScheduleExpressionTimezone`, `State`, `StartDate`, `EndDate`, or anything
> inside `Target` — ends up unset, and `State` returns to its `ENABLED` default.
> Read the schedule, change what you mean to change, and send the result back.
> Only the name, group, ARN and `CreationDate` survive regardless.

<!-- BEGIN overcast:capabilities -->

## Operations

All 12 listed operations are implemented.
Per-operation status, notes and AWS API links: [Scheduler operations](scheduler/operations.md).

<!-- END overcast:capabilities -->

## Related

- [EventBridge](./eventbridge.md) — the same targets, driven by event patterns
- [Pipes](./pipes.md) — the same targets, driven by a source
- [Step Functions](./stepfunctions.md) — one of the eight target types
- [All service pages](./README.md)
- [Service names and state overrides](../configuration.md#service-names)
- [AWS API reference](https://docs.aws.amazon.com/scheduler/latest/APIReference/Welcome.html)
