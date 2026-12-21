package kms_test

import (
	"net/http"
	"reflect"
	"testing"

	cborlib "github.com/fxamacker/cbor/v2"

	"github.com/overcast-sh/overcast/tests/helpers"
)

// Per the AWS API Reference (https://docs.aws.amazon.com/kms/latest/APIReference/API_KeyMetadata.html),
// KeyMetadata — the response element of CreateKey and DescribeKey — carries
// AWSAccountId, "the twelve-digit account ID of the AWS account that owns the
// KMS key", and the deprecated CustomerMasterKeySpec, of which the reference
// says "The KeySpec and CustomerMasterKeySpec fields have the same value"
// (#1906). The assertions decode into a generic map so that a missing member
// reads as missing rather than as a zero value.

const keyMetadataTestAccount = "123456789012"

// keyMetadataOf returns the KeyMetadata object of a JSON 1.1 response body.
func keyMetadataOf(t *testing.T, resp *http.Response) map[string]any {
	t.Helper()
	defer resp.Body.Close()
	helpers.AssertStatus(t, resp, http.StatusOK)
	var out map[string]any
	decodeJSON(t, resp, &out)
	meta, ok := out["KeyMetadata"].(map[string]any)
	if !ok {
		t.Fatalf("response has no KeyMetadata object: %v", out)
	}
	return meta
}

// assertAccountAndDeprecatedKeySpec checks the two members #1906 found missing.
func assertAccountAndDeprecatedKeySpec(t *testing.T, op string, meta map[string]any, wantKeySpec string) {
	t.Helper()
	if got, ok := meta["AWSAccountId"]; !ok {
		t.Errorf("%s: KeyMetadata.AWSAccountId missing; metadata = %v", op, meta)
	} else if got != keyMetadataTestAccount {
		t.Errorf("%s: KeyMetadata.AWSAccountId = %v, want %q", op, got, keyMetadataTestAccount)
	}
	if got, ok := meta["CustomerMasterKeySpec"]; !ok {
		t.Errorf("%s: KeyMetadata.CustomerMasterKeySpec missing; metadata = %v", op, meta)
	} else if got != wantKeySpec {
		t.Errorf("%s: KeyMetadata.CustomerMasterKeySpec = %v, want %q (equal to KeySpec)", op, got, wantKeySpec)
	}
	if got := meta["KeySpec"]; got != wantKeySpec {
		t.Errorf("%s: KeyMetadata.KeySpec = %v, want %q", op, got, wantKeySpec)
	}
}

func TestKeyMetadata_accountIDAndCustomerMasterKeySpec(t *testing.T) {
	cases := []struct {
		name     string
		keySpec  string
		keyUsage string
	}{
		{name: "symmetric", keySpec: "SYMMETRIC_DEFAULT", keyUsage: "ENCRYPT_DECRYPT"},
		{name: "rsa signing", keySpec: "RSA_2048", keyUsage: "SIGN_VERIFY"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Given: an account other than the default one
			srv := helpers.NewTestServer(t, helpers.WithAccountID(keyMetadataTestAccount))

			// When: a key is created and then described
			created := keyMetadataOf(t, kmsCall(t, srv, "CreateKey", map[string]any{
				"KeySpec":  tc.keySpec,
				"KeyUsage": tc.keyUsage,
			}))
			keyID, _ := created["KeyId"].(string)
			if keyID == "" {
				t.Fatalf("CreateKey returned no KeyId: %v", created)
			}
			described := keyMetadataOf(t, kmsCall(t, srv, "DescribeKey", map[string]any{"KeyId": keyID}))

			// Then: both responses name the owning account and repeat KeySpec
			// under its deprecated name
			assertAccountAndDeprecatedKeySpec(t, "CreateKey", created, tc.keySpec)
			assertAccountAndDeprecatedKeySpec(t, "DescribeKey", described, tc.keySpec)
		})
	}
}

func TestRPCv2CBOR_DescribeKey_accountIDAndCustomerMasterKeySpec(t *testing.T) {
	// Given: a key created in an account other than the default one
	srv := helpers.NewTestServer(t, helpers.WithAccountID(keyMetadataTestAccount))
	keyID := createKeyCBOR(t, srv, "cbor-metadata")

	// When: the key is described over Smithy RPC v2 CBOR
	resp := kmsCBORCall(t, srv, "DescribeKey", map[string]any{"KeyId": keyID})
	defer resp.Body.Close()

	// Then: the CBOR KeyMetadata carries the same two members
	helpers.AssertStatus(t, resp, http.StatusOK)
	var out struct {
		KeyMetadata map[string]any `cbor:"KeyMetadata"`
	}
	if err := cborlib.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode CBOR DescribeKey response: %v", err)
	}
	assertAccountAndDeprecatedKeySpec(t, "DescribeKey (CBOR)", out.KeyMetadata, "SYMMETRIC_DEFAULT")
}

// Per the AWS API Reference (API_KeyMetadata.html), KeyMetadata lists the
// algorithms a key supports: SigningAlgorithms for SIGN_VERIFY keys,
// EncryptionAlgorithms for ENCRYPT_DECRYPT keys and KeyAgreementAlgorithms for
// KEY_AGREEMENT keys, and the other two are absent (#2396). GetPublicKey
// reports the same lists for the same key.
func TestKeyMetadata_algorithmsFollowKeySpecAndUsage(t *testing.T) {
	rsaSigning := []any{
		"RSASSA_PSS_SHA_256", "RSASSA_PSS_SHA_384", "RSASSA_PSS_SHA_512",
		"RSASSA_PKCS1_V1_5_SHA_256", "RSASSA_PKCS1_V1_5_SHA_384", "RSASSA_PKCS1_V1_5_SHA_512",
	}
	cases := []struct {
		name, keySpec, keyUsage string
		field                   string
		want                    []any
	}{
		{"p256 signing", "ECC_NIST_P256", "SIGN_VERIFY", "SigningAlgorithms", []any{"ECDSA_SHA_256"}},
		{"p384 signing", "ECC_NIST_P384", "SIGN_VERIFY", "SigningAlgorithms", []any{"ECDSA_SHA_384"}},
		{"p521 signing", "ECC_NIST_P521", "SIGN_VERIFY", "SigningAlgorithms", []any{"ECDSA_SHA_512"}},
		{"secp256k1 signing", "ECC_SECG_P256K1", "SIGN_VERIFY", "SigningAlgorithms", []any{"ECDSA_SHA_256"}},
		{"rsa signing", "RSA_2048", "SIGN_VERIFY", "SigningAlgorithms", rsaSigning},
		{"rsa encryption", "RSA_2048", "ENCRYPT_DECRYPT", "EncryptionAlgorithms", []any{"RSAES_OAEP_SHA_1", "RSAES_OAEP_SHA_256"}},
		{"symmetric encryption", "SYMMETRIC_DEFAULT", "ENCRYPT_DECRYPT", "EncryptionAlgorithms", []any{"SYMMETRIC_DEFAULT"}},
		{"p256 key agreement", "ECC_NIST_P256", "KEY_AGREEMENT", "KeyAgreementAlgorithms", []any{"ECDH"}},
	}
	all := []string{"SigningAlgorithms", "EncryptionAlgorithms", "KeyAgreementAlgorithms"}
	check := func(t *testing.T, op string, meta map[string]any, field string, want []any) {
		t.Helper()
		for _, f := range all {
			got, present := meta[f]
			switch {
			case f == field && !reflect.DeepEqual(got, want):
				t.Errorf("%s: %s = %v, want %v", op, f, got, want)
			case f != field && present:
				t.Errorf("%s: %s = %v, want it absent for a %s key", op, f, got, field)
			}
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Given: a key of this spec and usage
			srv := helpers.NewTestServer(t)
			created := keyMetadataOf(t, kmsCall(t, srv, "CreateKey", map[string]any{
				"KeySpec": tc.keySpec, "KeyUsage": tc.keyUsage,
			}))
			keyID, _ := created["KeyId"].(string)

			// When: it is described
			described := keyMetadataOf(t, kmsCall(t, srv, "DescribeKey", map[string]any{"KeyId": keyID}))

			// Then: CreateKey and DescribeKey list only the algorithms for its usage
			check(t, "CreateKey", created, tc.field, tc.want)
			check(t, "DescribeKey", described, tc.field, tc.want)

			// And: GetPublicKey agrees, for the keys that have a public half
			// (no key material is generated for ECC_SECG_P256K1 yet, so it has no
			// public key to fetch).
			if tc.keySpec == "SYMMETRIC_DEFAULT" || tc.keySpec == "ECC_SECG_P256K1" {
				return
			}
			resp := kmsCall(t, srv, "GetPublicKey", map[string]any{"KeyId": keyID})
			defer resp.Body.Close()
			helpers.AssertStatus(t, resp, http.StatusOK)
			var pub map[string]any
			decodeJSON(t, resp, &pub)
			check(t, "GetPublicKey", pub, tc.field, tc.want)
		})
	}
}
