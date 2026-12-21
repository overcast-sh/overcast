package kms

import (
	"context"
	"net/http"
	"time"

	"github.com/overcast-sh/overcast/internal/protocol"
	"github.com/overcast-sh/overcast/internal/serviceutil"
)

// Automatic key rotation: EnableKeyRotation, DisableKeyRotation and
// GetKeyRotationStatus.
//
// AWS reference:
//   - https://docs.aws.amazon.com/kms/latest/APIReference/API_EnableKeyRotation.html
//   - https://docs.aws.amazon.com/kms/latest/APIReference/API_DisableKeyRotation.html
//   - https://docs.aws.amazon.com/kms/latest/APIReference/API_GetKeyRotationStatus.html
//
// RotationPeriodInDays is 90-2560 and defaults to 365. Automatic rotation is
// supported only for symmetric encryption keys; EnableKeyRotation and
// DisableKeyRotation answer UnsupportedOperationException for any other spec.
// GetKeyRotationStatus reads an asymmetric key as not rotating, because
// terraform-provider-aws calls it for every AWS_KMS key whatever its spec
// (#2369). Rotation is off for a new key. The three operations answer KMSInvalidStateException for a
// key pending deletion, and Enable/Disable answer DisabledException for a
// disabled key; GetKeyRotationStatus lists no DisabledException, so it reads
// a disabled key. Overcast keeps the rotation setting and the next date but
// never rotates key material.

const (
	defaultRotationPeriodDays = 365
	minRotationPeriodDays     = 90
	maxRotationPeriodDays     = 2560
)

type enableKeyRotationRequest struct {
	KeyId                string `json:"KeyId" cbor:"KeyId"`
	RotationPeriodInDays *int   `json:"RotationPeriodInDays,omitempty" cbor:"RotationPeriodInDays,omitempty"`
}

type getKeyRotationStatusResponse struct {
	KeyId                string  `json:"KeyId" cbor:"KeyId"`
	KeyRotationEnabled   bool    `json:"KeyRotationEnabled" cbor:"KeyRotationEnabled"`
	NextRotationDate     float64 `json:"NextRotationDate,omitempty" cbor:"NextRotationDate,omitempty"`
	RotationPeriodInDays int     `json:"RotationPeriodInDays,omitempty" cbor:"RotationPeriodInDays,omitempty"`
}

func errInvalidState(arn string) *protocol.AWSError {
	return &protocol.AWSError{
		Code:       "KMSInvalidStateException",
		Message:    arn + " is pending deletion.",
		HTTPStatus: http.StatusBadRequest,
	}
}

// resolveRotationKey resolves the key and applies the checks the three
// rotation operations share. requireEnabled is true for Enable and Disable.
// requireSymmetric is false for GetKeyRotationStatus.
func (h *Handler) resolveRotationKey(ctx context.Context, keyID string, requireEnabled, requireSymmetric bool) (*Key, *protocol.AWSError) {
	k, aerr := h.resolveKeyForTyped(ctx, keyID)
	if aerr != nil {
		return nil, aerr
	}
	if k.KeyState == "PendingDeletion" {
		return nil, errInvalidState(k.ARN)
	}
	if requireEnabled && !k.Enabled {
		return nil, errDisabled(k.KeyID)
	}
	if requireSymmetric && k.KeySpec != "SYMMETRIC_DEFAULT" {
		return nil, &protocol.AWSError{
			Code:       "UnsupportedOperationException",
			Message:    k.ARN + " key spec " + k.KeySpec + " does not support automatic key rotation.",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	return k, nil
}

func (h *Handler) enableKeyRotationTyped(ctx context.Context, req *enableKeyRotationRequest) (*struct{}, *protocol.AWSError) {
	period := defaultRotationPeriodDays
	if req.RotationPeriodInDays != nil {
		period = *req.RotationPeriodInDays
		if period < minRotationPeriodDays || period > maxRotationPeriodDays {
			return nil, errRange("rotationPeriodInDays", period, minRotationPeriodDays, maxRotationPeriodDays)
		}
	}
	k, aerr := h.resolveRotationKey(ctx, req.KeyId, true, true)
	if aerr != nil {
		return nil, aerr
	}
	now := h.clk.Now()
	k.RotationEnabled = true
	k.RotationPeriodDays = period
	k.RotationEnabledAt = &now
	if err := h.store.PutKey(ctx, k); err != nil {
		return nil, protocol.ErrInternalError
	}
	return &struct{}{}, nil
}

func (h *Handler) disableKeyRotationTyped(ctx context.Context, req *keyIDRequest) (*struct{}, *protocol.AWSError) {
	k, aerr := h.resolveRotationKey(ctx, req.KeyId, true, true)
	if aerr != nil {
		return nil, aerr
	}
	k.RotationEnabled = false
	k.RotationPeriodDays = 0
	k.RotationEnabledAt = nil
	if err := h.store.PutKey(ctx, k); err != nil {
		return nil, protocol.ErrInternalError
	}
	return &struct{}{}, nil
}

func (h *Handler) getKeyRotationStatusTyped(ctx context.Context, req *keyIDRequest) (*getKeyRotationStatusResponse, *protocol.AWSError) {
	k, aerr := h.resolveRotationKey(ctx, req.KeyId, false, false)
	if aerr != nil {
		return nil, aerr
	}
	out := &getKeyRotationStatusResponse{KeyId: k.KeyID, KeyRotationEnabled: k.RotationEnabled}
	if k.RotationEnabled && k.RotationEnabledAt != nil {
		next := k.RotationEnabledAt.Add(time.Duration(k.RotationPeriodDays) * 24 * time.Hour)
		out.NextRotationDate = float64(next.UnixMilli()) / 1000.0
		out.RotationPeriodInDays = k.RotationPeriodDays
	}
	return out, nil
}

// Legacy JSON 1.1 entry points; the logic is in the typed functions above.

func (h *Handler) EnableKeyRotation(w http.ResponseWriter, r *http.Request) {
	var req enableKeyRotationRequest
	if !serviceutil.DecodeJSON(w, r, &req) {
		return
	}
	out, aerr := h.enableKeyRotationTyped(r.Context(), &req)
	if aerr != nil {
		protocol.WriteJSONError(w, r, aerr)
		return
	}
	protocol.WriteAWSJSON(w, r, http.StatusOK, out, "application/x-amz-json-1.1")
}

func (h *Handler) DisableKeyRotation(w http.ResponseWriter, r *http.Request) {
	var req keyIDRequest
	if !serviceutil.DecodeJSON(w, r, &req) {
		return
	}
	out, aerr := h.disableKeyRotationTyped(r.Context(), &req)
	if aerr != nil {
		protocol.WriteJSONError(w, r, aerr)
		return
	}
	protocol.WriteAWSJSON(w, r, http.StatusOK, out, "application/x-amz-json-1.1")
}

func (h *Handler) GetKeyRotationStatus(w http.ResponseWriter, r *http.Request) {
	var req keyIDRequest
	if !serviceutil.DecodeJSON(w, r, &req) {
		return
	}
	out, aerr := h.getKeyRotationStatusTyped(r.Context(), &req)
	if aerr != nil {
		protocol.WriteJSONError(w, r, aerr)
		return
	}
	protocol.WriteAWSJSON(w, r, http.StatusOK, out, "application/x-amz-json-1.1")
}
