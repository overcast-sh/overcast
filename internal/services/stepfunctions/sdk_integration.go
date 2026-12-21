package stepfunctions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/overcast-sh/overcast/internal/awsshapes"
	"github.com/overcast-sh/overcast/internal/sdkcall"
)

// AWS SDK service integrations: `arn:aws:states:::aws-sdk:<service>:<action>`.
//
// Request building, response decoding and the SDK's error naming live in
// internal/sdkcall, which EventBridge Scheduler's universal targets use too.
// What stays here is Step Functions' own part: mapping a failure onto a state
// error, and CreateStateMachine's definition-time checks — a Resource naming an
// action AWS does not have is rejected, as are Parameters naming a member it
// does not take.

// invokeAWSSDK runs one aws-sdk integration through internal/sdkcall, the
// dispatcher EventBridge Scheduler's universal targets share.
func (in *interpreter) invokeAWSSDK(ctx context.Context, service, action string, payload any) (any, *stateError) {
	params, ok := payload.(map[string]any)
	if !ok {
		if payload != nil {
			return nil, newStateError(errParameterPathFailure, "aws-sdk:%s:%s requires Parameters that are a JSON object", service, action)
		}
		params = map[string]any{}
	}
	call, rerr := sdkcall.Resolve(service, action)
	if rerr != nil {
		// A service/action AWS does not model is a definition error, reported
		// here as States.Runtime for a state machine that predates the check; a
		// modeled one Overcast cannot run is an Overcast gap and fails loudly.
		if rerr.Kind == sdkcall.Unsupported {
			return nil, unsupportedError("%s", rerr.Message)
		}
		return nil, newStateError(errRuntime, "%s", rerr.Message)
	}
	result, err := call.Invoke(ctx, in.handler.router, in.region, params)
	if err == nil {
		return result, nil
	}
	var callErr *sdkcall.CallError
	var decodeErr *sdkcall.DecodeError
	switch {
	case errors.As(err, &callErr):
		return nil, &stateError{name: callErr.Name, cause: callErr.Cause}
	case errors.As(err, &decodeErr):
		return nil, newStateError(errTaskFailed, "%s", decodeErr.Error())
	}
	return nil, newStateError(errRuntime, "aws-sdk:%s:%s: %v", service, action, err)
}

// ─── Definition-time validation ───────────────────────────────────────────────

// validateSDKTask rejects, at CreateStateMachine, what AWS rejects there for an
// aws-sdk Task: a Resource naming no AWS action (or a pattern SDK integrations
// do not offer), and static Parameters/Arguments naming a member the action
// does not take. Anything valid that Overcast cannot run still provisions and
// fails at run time, like every other gap.
func validateSDKTask(state *aslState, loc, service string, integration taskIntegration) error {
	notRecognised := resourceNotRecognized(loc, state.Resource)
	if integration.pattern != "" && integration.pattern != patternWaitForTaskToken {
		return notRecognised
	}
	op, found := sdkcall.Find(service, integration.action)
	if !found {
		return notRecognised
	}
	svc, ok, err := awsshapes.Lookup(op.Service)
	if err != nil || !ok {
		return nil
	}
	shape, ok := svc.Operation(op.Name)
	if !ok {
		return nil
	}
	if shape.HasEventStream() {
		return notRecognised
	}
	for _, raw := range []json.RawMessage{state.Parameters, state.Arguments} {
		var fields map[string]json.RawMessage
		if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil {
			continue
		}
		for field := range fields {
			name := strings.TrimSuffix(field, ".$")
			if sdkcall.Member(shape.Input, name) == nil {
				return invalidDefinitionf("%s: The field %q is not supported by Step Functions", loc, name)
			}
		}
	}
	return nil
}

// resourceNotRecognized is AWS's CreateStateMachine refusal of a Task
// Resource naming an integration it does not offer.
func resourceNotRecognized(loc, resource string) error {
	return invalidDefinitionf("%s: The resource provided %s is not recognized. The value is not a valid resource ARN, or the resource is not available in this region.", loc, resource)
}
