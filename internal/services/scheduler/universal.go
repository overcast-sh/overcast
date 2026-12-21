package scheduler

// Universal targets: `arn:aws:scheduler:::aws-sdk:<service>:<action>`.
//
// A universal target calls any AWS API action with the schedule's Input as the
// request parameters. The action is resolved and called by internal/sdkcall,
// the dispatcher Step Functions' `aws-sdk:` integrations use, so a schedule
// firing reaches the emulated service in-process through the root router and
// sees that service's own validation and errors. Parameter names are
// PascalCase, as AWS spells them for universal targets.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/overcast-sh/overcast/internal/middleware"
	"github.com/overcast-sh/overcast/internal/protocol"
	"github.com/overcast-sh/overcast/internal/sdkcall"
)

// universalTargetARN matches the ARN of a universal target in any partition.
var universalTargetARN = regexp.MustCompile(`^arn:aws[a-z-]*:scheduler:::aws-sdk:([a-z0-9]+):([A-Za-z0-9]+)$`)

// parseUniversalTarget splits a universal target ARN into the SDK service name
// and action as written ("rds", "stopDBInstance").
func parseUniversalTarget(arn string) (service, action string, ok bool) {
	m := universalTargetARN.FindStringSubmatch(arn)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// universalParams reads a universal target's Input as the action's parameters.
// An empty Input is an action with no parameters.
func universalParams(input string) (map[string]any, error) {
	if input == "" {
		return map[string]any{}, nil
	}
	var params map[string]any
	if err := json.Unmarshal([]byte(input), &params); err != nil || params == nil {
		return nil, errors.New("Input must be a JSON object of the action's parameters")
	}
	return params, nil
}

// validateUniversalTarget refuses at CreateSchedule/UpdateSchedule a universal
// target that could never fire: an action AWS does not have, one Overcast does
// not emulate, an Input that is not a JSON object, or a parameter the action
// does not take. A valid action whose emulation answers 501 is accepted, as
// every other emulation gap is.
func validateUniversalTarget(service, action, input string) *protocol.AWSError {
	call, rerr := sdkcall.Resolve(service, action)
	if rerr != nil {
		switch rerr.Kind {
		case sdkcall.NotAnAction:
			return validationError(fmt.Sprintf(
				"Invalid Target.Arn: aws-sdk:%s:%s is not a universal target. The service is the SDK client name in lower case and the action starts with a lower-case letter, for example aws-sdk:rds:stopDBInstance.",
				service, action))
		case sdkcall.Unsupported:
			return validationError(fmt.Sprintf(
				"Overcast does not emulate the universal target aws-sdk:%s:%s: %s.",
				service, action, rerr.Message))
		case sdkcall.Internal:
			return &protocol.AWSError{Code: "InternalFailure", Message: rerr.Message, HTTPStatus: 500}
		default:
			return &protocol.AWSError{Code: "InternalFailure", Message: rerr.Message, HTTPStatus: 500}
		}
	}
	params, err := universalParams(input)
	if err != nil {
		return validationError("Invalid Target.Input: " + err.Error() + ".")
	}
	for name := range params {
		if sdkcall.Member(call.Input(), name) == nil {
			return validationError(fmt.Sprintf(
				"Invalid Target.Input: %q is not a parameter of %s.", name, call.Operation().Name))
		}
	}
	return nil
}

// deliverUniversal runs one attempt of a universal target.
func (s *Service) deliverUniversal(ctx context.Context, service, action string, params map[string]any) error {
	if s.router == nil {
		return errors.New("target router is not configured")
	}
	call, rerr := sdkcall.Resolve(service, action)
	if rerr != nil {
		return rerr
	}
	_, err := call.Invoke(ctx, s.router, middleware.RegionFromContext(ctx, s.cfg.Region), params)
	return err
}
