package kms_test

// ECDSA signing on ECC_NIST_* keys (#2353) and automatic key rotation (#2354).
//
// AWS reference:
//   - https://docs.aws.amazon.com/kms/latest/APIReference/API_GetPublicKey.html
//     PublicKey is "the exported public key ... in DER-encoded X.509
//     SubjectPublicKeyInfo format".
//   - https://docs.aws.amazon.com/kms/latest/developerguide/symm-asymm-choose-key-spec.html
//     ECC_NIST_P256 signs with ECDSA_SHA_256, P384 with ECDSA_SHA_384, P521
//     with ECDSA_SHA_512; the signature is an ASN.1 DER ECDSA-Sig-Value.
//   - https://docs.aws.amazon.com/kms/latest/APIReference/API_GetKeyRotationStatus.html
//   - https://docs.aws.amazon.com/kms/latest/APIReference/API_EnableKeyRotation.html
//     RotationPeriodInDays 90-2560, default 365; asymmetric keys answer
//     UnsupportedOperationException, but GetKeyRotationStatus reads them as
//     not rotating (#2369).

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/x509"
	"net/http"
	"testing"

	"github.com/overcast-sh/overcast/tests/helpers"
)

func ecPublicKeyOf(t *testing.T, srv *helpers.TestServer, keyID string) *ecdsa.PublicKey {
	t.Helper()
	resp := kmsCall(t, srv, "GetPublicKey", map[string]any{"KeyId": keyID})
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	var out struct {
		PublicKey         []byte   `json:"PublicKey"`
		KeySpec           string   `json:"KeySpec"`
		SigningAlgorithms []string `json:"SigningAlgorithms"`
	}
	decodeJSON(t, resp, &out)
	pub, err := x509.ParsePKIXPublicKey(out.PublicKey)
	if err != nil {
		t.Fatalf("parse public key: %v", err)
	}
	ecPub, ok := pub.(*ecdsa.PublicKey)
	if !ok {
		t.Fatalf("public key is %T, want *ecdsa.PublicKey", pub)
	}
	if len(out.SigningAlgorithms) != 1 {
		t.Errorf("SigningAlgorithms = %v, want exactly one for %s", out.SigningAlgorithms, out.KeySpec)
	}
	return ecPub
}

func TestSignVerify_ECDSA(t *testing.T) {
	cases := []struct {
		spec, alg string
		hash      crypto.Hash
	}{
		{"ECC_NIST_P256", "ECDSA_SHA_256", crypto.SHA256},
		{"ECC_NIST_P384", "ECDSA_SHA_384", crypto.SHA384},
		{"ECC_NIST_P521", "ECDSA_SHA_512", crypto.SHA512},
	}
	for _, tc := range cases {
		t.Run(tc.spec, func(t *testing.T) {
			// Given: an ECC signing key
			srv := helpers.NewTestServer(t)
			keyID := createSigningKey(t, srv, tc.spec, "SIGN_VERIFY")

			// When: signing a RAW message
			sig := signWith(t, srv, keyID, signMessage, "RAW", tc.alg)

			// Then: the signature verifies against the public half locally
			h := tc.hash.New()
			h.Write(signMessage)
			if !ecdsa.VerifyASN1(ecPublicKeyOf(t, srv, keyID), h.Sum(nil), sig) {
				t.Error("signature does not verify against GetPublicKey's key")
			}

			// And: the Verify operation accepts it, and refuses a tampered message
			ok := verifyCall(t, srv, keyID, signMessage, "RAW", sig, tc.alg)
			defer ok.Body.Close()
			helpers.AssertStatus(t, ok, http.StatusOK)
			bad := verifyCall(t, srv, keyID, []byte("another message"), "RAW", sig, tc.alg)
			defer bad.Body.Close()
			helpers.AssertStatus(t, bad, http.StatusBadRequest)
			helpers.AssertJSONError(t, bad, "KMSInvalidSignatureException")
		})
	}
}

func TestSign_ECDSAMessageTypeDigest(t *testing.T) {
	// Given: a P-256 key and a SHA-256 digest of the message
	srv := helpers.NewTestServer(t)
	keyID := createSigningKey(t, srv, "ECC_NIST_P256", "SIGN_VERIFY")
	h := crypto.SHA256.New()
	h.Write(signMessage)
	digest := h.Sum(nil)

	// When: signing the digest
	sig := signWith(t, srv, keyID, digest, "DIGEST", "ECDSA_SHA_256")

	// Then: it verifies as a signature over the digest
	if !ecdsa.VerifyASN1(ecPublicKeyOf(t, srv, keyID), digest, sig) {
		t.Error("digest signature does not verify")
	}
}

func TestSign_ECDSAWrongAlgorithmForCurve(t *testing.T) {
	// Given: a P-256 key
	srv := helpers.NewTestServer(t)
	keyID := createSigningKey(t, srv, "ECC_NIST_P256", "SIGN_VERIFY")

	// When: signing with the P-384 hash
	resp := kmsCall(t, srv, "Sign", map[string]any{
		"KeyId": keyID, "Message": signMessage, "SigningAlgorithm": "ECDSA_SHA_384",
	})
	defer resp.Body.Close()

	// Then: InvalidKeyUsageException
	helpers.AssertStatus(t, resp, http.StatusBadRequest)
	helpers.AssertJSONError(t, resp, "InvalidKeyUsageException")
}

func rotationStatus(t *testing.T, srv *helpers.TestServer, keyID string) (enabled bool, period int, next float64) {
	t.Helper()
	resp := kmsCall(t, srv, "GetKeyRotationStatus", map[string]any{"KeyId": keyID})
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	var out struct {
		KeyId                string  `json:"KeyId"`
		KeyRotationEnabled   bool    `json:"KeyRotationEnabled"`
		RotationPeriodInDays int     `json:"RotationPeriodInDays"`
		NextRotationDate     float64 `json:"NextRotationDate"`
	}
	decodeJSON(t, resp, &out)
	if out.KeyId != keyID {
		t.Errorf("KeyId = %q, want %q", out.KeyId, keyID)
	}
	return out.KeyRotationEnabled, out.RotationPeriodInDays, out.NextRotationDate
}

func TestKeyRotation_defaultOffThenEnableDisable(t *testing.T) {
	// Given: a new symmetric key
	srv := helpers.NewTestServer(t)
	keyID := createKey(t, srv, "rotating")

	// Then: rotation is off
	if enabled, _, _ := rotationStatus(t, srv, keyID); enabled {
		t.Fatal("KeyRotationEnabled = true on a new key")
	}

	// When: enabling with the default period
	resp := kmsCall(t, srv, "EnableKeyRotation", map[string]any{"KeyId": keyID})
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)

	// Then: on, 365 days, with a next date
	enabled, period, next := rotationStatus(t, srv, keyID)
	if !enabled || period != 365 || next == 0 {
		t.Errorf("status = enabled %v period %d next %v, want true 365 non-zero", enabled, period, next)
	}

	// When: enabling again with a custom period
	resp2 := kmsCall(t, srv, "EnableKeyRotation", map[string]any{"KeyId": keyID, "RotationPeriodInDays": 90})
	defer resp2.Body.Close()
	helpers.AssertStatus(t, resp2, http.StatusOK)
	if _, period, _ := rotationStatus(t, srv, keyID); period != 90 {
		t.Errorf("period = %d, want 90", period)
	}

	// When: disabling
	resp3 := kmsCall(t, srv, "DisableKeyRotation", map[string]any{"KeyId": keyID})
	defer resp3.Body.Close()
	helpers.AssertStatus(t, resp3, http.StatusOK)
	if enabled, _, _ := rotationStatus(t, srv, keyID); enabled {
		t.Error("KeyRotationEnabled = true after DisableKeyRotation")
	}
}

func TestKeyRotation_periodOutOfRange(t *testing.T) {
	srv := helpers.NewTestServer(t)
	keyID := createKey(t, srv, "rotating")
	for _, days := range []int{89, 2561} {
		resp := kmsCall(t, srv, "EnableKeyRotation", map[string]any{"KeyId": keyID, "RotationPeriodInDays": days})
		helpers.AssertStatus(t, resp, http.StatusBadRequest)
		helpers.AssertJSONError(t, resp, "ValidationException")
		resp.Body.Close()
	}
}

func TestKeyRotation_asymmetricKey(t *testing.T) {
	// Given: an asymmetric key
	srv := helpers.NewTestServer(t)
	keyID := createSigningKey(t, srv, "ECC_NIST_P256", "SIGN_VERIFY")

	// Then: GetKeyRotationStatus reads it as not rotating. terraform-provider-aws
	// calls it for every AWS_KMS key (internal/service/kms/key.go,
	// findKeyRotationEnabledByKeyID) and fails the read on any other error.
	if enabled, period, next := rotationStatus(t, srv, keyID); enabled || period != 0 || next != 0 {
		t.Errorf("status = enabled %v period %d next %v, want false 0 0", enabled, period, next)
	}

	// And: enabling or disabling rotation is refused
	for _, action := range []string{"EnableKeyRotation", "DisableKeyRotation"} {
		resp := kmsCall(t, srv, action, map[string]any{"KeyId": keyID})
		helpers.AssertStatus(t, resp, http.StatusBadRequest)
		helpers.AssertJSONError(t, resp, "UnsupportedOperationException")
		resp.Body.Close()
	}
}

func TestKeyRotation_unknownAndDisabledKeys(t *testing.T) {
	srv := helpers.NewTestServer(t)

	resp := kmsCall(t, srv, "GetKeyRotationStatus", map[string]any{"KeyId": "1234abcd-12ab-34cd-56ef-1234567890ab"})
	helpers.AssertStatus(t, resp, http.StatusBadRequest)
	helpers.AssertJSONError(t, resp, "NotFoundException")
	resp.Body.Close()

	// Given: a disabled key
	keyID := createKey(t, srv, "disabled")
	d := kmsCall(t, srv, "DisableKey", map[string]any{"KeyId": keyID})
	d.Body.Close()

	// Then: Enable and Disable answer DisabledException, Get still reads
	for _, action := range []string{"EnableKeyRotation", "DisableKeyRotation"} {
		resp := kmsCall(t, srv, action, map[string]any{"KeyId": keyID})
		helpers.AssertStatus(t, resp, http.StatusBadRequest)
		helpers.AssertJSONError(t, resp, "DisabledException")
		resp.Body.Close()
	}
	rotationStatus(t, srv, keyID)
}

func TestKeyRotation_pendingDeletion(t *testing.T) {
	srv := helpers.NewTestServer(t)
	keyID := createKey(t, srv, "doomed")
	d := kmsCall(t, srv, "ScheduleKeyDeletion", map[string]any{"KeyId": keyID, "PendingWindowInDays": 7})
	d.Body.Close()
	resp := kmsCall(t, srv, "GetKeyRotationStatus", map[string]any{"KeyId": keyID})
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusBadRequest)
	helpers.AssertJSONError(t, resp, "KMSInvalidStateException")
}

func TestKeyRotation_rpcV2CBOR(t *testing.T) {
	srv := helpers.NewTestServer(t)
	keyID := createKey(t, srv, "cbor")
	for _, action := range []string{"EnableKeyRotation", "GetKeyRotationStatus", "DisableKeyRotation"} {
		resp := kmsCBORCall(t, srv, action, map[string]any{"KeyId": keyID})
		helpers.AssertStatus(t, resp, http.StatusOK)
		resp.Body.Close()
	}
}

func TestGetPublicKey_ECCKeyAgreementAlgorithms(t *testing.T) {
	// Given: an ECC key created for KEY_AGREEMENT
	srv := helpers.NewTestServer(t)
	keyID := createSigningKey(t, srv, "ECC_NIST_P256", "KEY_AGREEMENT")

	// When: fetching its public key
	resp := kmsCall(t, srv, "GetPublicKey", map[string]any{"KeyId": keyID})
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	var out struct {
		KeyAgreementAlgorithms []string `json:"KeyAgreementAlgorithms"`
		SigningAlgorithms      []string `json:"SigningAlgorithms"`
	}
	decodeJSON(t, resp, &out)

	// Then: ECDH is the only agreement algorithm and no signing algorithms appear
	if len(out.KeyAgreementAlgorithms) != 1 || out.KeyAgreementAlgorithms[0] != "ECDH" || len(out.SigningAlgorithms) != 0 {
		t.Errorf("algorithms = %v / %v, want [ECDH] and none", out.KeyAgreementAlgorithms, out.SigningAlgorithms)
	}
}
