package kms

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	_ "crypto/sha256" // registers crypto.SHA256 for Hash.New
	_ "crypto/sha512" // registers crypto.SHA384 and crypto.SHA512 for Hash.New
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/overcast-sh/overcast/internal/protocol"
)

// Sign and Verify.
//
// AWS reference:
//   - https://docs.aws.amazon.com/kms/latest/APIReference/API_Sign.html
//   - https://docs.aws.amazon.com/kms/latest/APIReference/API_Verify.html
//   - https://docs.aws.amazon.com/kms/latest/developerguide/symm-asymm-choose-key-spec.html
//     (which signing algorithms each key spec supports)
//
// Message is 1-4096 bytes, Signature 1-6144, SigningAlgorithm is required and
// MessageType is RAW (default) | DIGEST | EXTERNAL_MU. With RAW, KMS hashes
// the message with the algorithm's hash; with DIGEST it skips that step, and
// "the length of the Message value must match the length of hashed messages
// for the specified signing algorithm". A KMS key whose KeyUsage is not
// SIGN_VERIFY, or a signing algorithm "incompatible with the type of key
// material in the KMS key (KeySpec)", is InvalidKeyUsageException (400).
// Verify never answers SignatureValid:false: "If the signature verification
// fails, the Verify operation fails with an KMSInvalidSignatureException".

const (
	maxSignMessageBytes = 4096
	maxSignatureBytes   = 6144

	messageTypeRaw        = "RAW"
	messageTypeDigest     = "DIGEST"
	messageTypeExternalMu = "EXTERNAL_MU"
)

// signingAlgorithmEnum is SigningAlgorithmSpec's Valid Values, in the order the
// API Reference lists them.
var signingAlgorithmEnum = []string{
	"RSASSA_PSS_SHA_256", "RSASSA_PSS_SHA_384", "RSASSA_PSS_SHA_512",
	"RSASSA_PKCS1_V1_5_SHA_256", "RSASSA_PKCS1_V1_5_SHA_384", "RSASSA_PKCS1_V1_5_SHA_512",
	"ECDSA_SHA_256", "ECDSA_SHA_384", "ECDSA_SHA_512",
	"SM2DSA", "ML_DSA_SHAKE_256", "ED25519_SHA_512", "ED25519_PH_SHA_512",
}

var rsaSigningAlgorithms = []string{
	"RSASSA_PSS_SHA_256", "RSASSA_PSS_SHA_384", "RSASSA_PSS_SHA_512",
	"RSASSA_PKCS1_V1_5_SHA_256", "RSASSA_PKCS1_V1_5_SHA_384", "RSASSA_PKCS1_V1_5_SHA_512",
}

// keySpecSigningAlgorithms is the developer guide's "Supported signing
// algorithms" tables: every RSA spec takes all six RSASSA algorithms, each
// ECC curve exactly one ECDSA hash, Ed25519 its two EdDSA variants, SM2 SM2DSA
// and every ML-DSA spec ML_DSA_SHAKE_256. A spec absent here (SYMMETRIC_DEFAULT,
// HMAC_*) has no signing algorithm at all.
var keySpecSigningAlgorithms = map[string][]string{
	"RSA_2048":              rsaSigningAlgorithms,
	"RSA_3072":              rsaSigningAlgorithms,
	"RSA_4096":              rsaSigningAlgorithms,
	"ECC_NIST_P256":         {"ECDSA_SHA_256"},
	"ECC_NIST_P384":         {"ECDSA_SHA_384"},
	"ECC_NIST_P521":         {"ECDSA_SHA_512"},
	"ECC_SECG_P256K1":       {"ECDSA_SHA_256"},
	"ECC_NIST_EDWARDS25519": {"ED25519_SHA_512", "ED25519_PH_SHA_512"},
	"SM2":                   {"SM2DSA"},
	"ML_DSA_44":             {"ML_DSA_SHAKE_256"},
	"ML_DSA_65":             {"ML_DSA_SHAKE_256"},
	"ML_DSA_87":             {"ML_DSA_SHAKE_256"},
}

// keyAlgorithms returns the algorithm list KeyMetadata and GetPublicKey carry
// for a key: signing algorithms for SIGN_VERIFY, encryption algorithms for
// ENCRYPT_DECRYPT, key agreement algorithms for KEY_AGREEMENT. Only the list
// for the key's usage is non-nil, as in the API Reference's KeyMetadata.
func keyAlgorithms(keySpec, keyUsage string) (signing, encryption, keyAgreement []string) {
	switch keyUsage {
	case "SIGN_VERIFY":
		signing = keySpecSigningAlgorithms[keySpec]
	case "ENCRYPT_DECRYPT":
		switch {
		case keySpec == "SYMMETRIC_DEFAULT":
			encryption = []string{"SYMMETRIC_DEFAULT"}
		case strings.HasPrefix(keySpec, "RSA_"):
			encryption = []string{"RSAES_OAEP_SHA_1", "RSAES_OAEP_SHA_256"}
		case keySpec == "SM2":
			encryption = []string{"SM2PKE"}
		}
	case "KEY_AGREEMENT":
		if strings.HasPrefix(keySpec, "ECC_") || keySpec == "SM2" {
			keyAgreement = []string{"ECDH"}
		}
	}
	return signing, encryption, keyAgreement
}

// rsaScheme is how an RSASSA_* algorithm signs: the hash named by its suffix,
// with PSS or PKCS #1 v1.5 padding. KMS's PSS uses the same hash for MGF1 and a
// salt as long as the hash ("SHA-256 for both the message digest and the MGF1
// mask generation function along with a 256-bit salt").
type rsaScheme struct {
	hash crypto.Hash
	pss  bool
}

var rsaSchemes = map[string]rsaScheme{
	"RSASSA_PSS_SHA_256":        {crypto.SHA256, true},
	"RSASSA_PSS_SHA_384":        {crypto.SHA384, true},
	"RSASSA_PSS_SHA_512":        {crypto.SHA512, true},
	"RSASSA_PKCS1_V1_5_SHA_256": {crypto.SHA256, false},
	"RSASSA_PKCS1_V1_5_SHA_384": {crypto.SHA384, false},
	"RSASSA_PKCS1_V1_5_SHA_512": {crypto.SHA512, false},
}

// signingInput is the part of a Sign or Verify request the two share.
type signingInput struct {
	op               string
	keyID            string
	message          []byte
	messageType      string
	signingAlgorithm string
}

// validateSigningRequest checks the request shape before any key is looked up,
// the same ordering the other KMS operations here use.
func validateSigningRequest(in signingInput) *protocol.AWSError {
	if in.signingAlgorithm == "" {
		return errValidation("1 validation error detected: Value null at 'signingAlgorithm' failed to satisfy constraint: Member must not be null")
	}
	if !slices.Contains(signingAlgorithmEnum, in.signingAlgorithm) {
		return errValidation(fmt.Sprintf(
			"1 validation error detected: Value '%s' at 'signingAlgorithm' failed to satisfy constraint: "+
				"Member must satisfy enum value set: [%s]", in.signingAlgorithm, strings.Join(signingAlgorithmEnum, ", ")))
	}
	switch in.messageType {
	case "", messageTypeRaw, messageTypeDigest, messageTypeExternalMu:
	default:
		return errValidation(fmt.Sprintf(
			"1 validation error detected: Value '%s' at 'messageType' failed to satisfy constraint: "+
				"Member must satisfy enum value set: [RAW, DIGEST, EXTERNAL_MU]", in.messageType))
	}
	if len(in.message) < 1 || len(in.message) > maxSignMessageBytes {
		return errValidation(fmt.Sprintf(
			"1 validation error detected: Value at 'message' failed to satisfy constraint: "+
				"Member must have length between 1 and %d", maxSignMessageBytes))
	}
	return nil
}

// signingKey is the key material and scheme a validated Sign or Verify request
// resolves to: an RSA key with its RSASSA scheme, or an ECDSA key with the hash
// its algorithm names.
type signingKey struct {
	key  *Key
	hash crypto.Hash
	rsa  *rsa.PrivateKey
	ec   *ecdsa.PrivateKey
	pss  bool
}

// ecdsaHashes is the hash each ECDSA_SHA_n algorithm signs with.
var ecdsaHashes = map[string]crypto.Hash{
	"ECDSA_SHA_256": crypto.SHA256,
	"ECDSA_SHA_384": crypto.SHA384,
	"ECDSA_SHA_512": crypto.SHA512,
}

// resolveSigningKey returns the key material a validated Sign or Verify
// request names, after the key checks AWS makes: the key exists and is
// enabled, its KeyUsage is SIGN_VERIFY, and its KeySpec supports the
// algorithm.
func (h *Handler) resolveSigningKey(ctx context.Context, in signingInput) (*signingKey, *protocol.AWSError) {
	k, aerr := h.resolveEnabledKeyForTyped(ctx, in.keyID)
	if aerr != nil {
		return nil, aerr
	}
	if k.KeyUsage != "SIGN_VERIFY" {
		return nil, errInvalidKeyUsage(fmt.Sprintf(
			"%s key usage is %s which is not valid for %s.", k.ARN, k.KeyUsage, in.op))
	}
	if !slices.Contains(keySpecSigningAlgorithms[k.KeySpec], in.signingAlgorithm) {
		return nil, errInvalidKeyUsage(fmt.Sprintf(
			"Algorithm %s is incompatible with key spec %s.", in.signingAlgorithm, k.KeySpec))
	}
	sk := &signingKey{key: k}
	if scheme, isRSA := rsaSchemes[in.signingAlgorithm]; isRSA && k.RSAPrivKey != nil {
		if p, err := parseRSAPrivateKey(k.RSAPrivKey); err == nil {
			sk.rsa, sk.hash, sk.pss = p, scheme.hash, scheme.pss
		}
	}
	if hash, isEC := ecdsaHashes[in.signingAlgorithm]; isEC && k.ECPrivKey != nil {
		if p, err := parseECPrivateKey(k.ECPrivKey); err == nil {
			sk.ec, sk.hash = p, hash
		}
	}
	if sk.rsa == nil && sk.ec == nil {
		// A key spec AWS signs with but Overcast generates no key pair for
		// (generateKeyMaterial makes RSA_2048 and the NIST ECC curves only).
		// Refused with a non-retryable 400 rather than a signature the
		// algorithm label does not describe, or a 500 every SDK retries.
		return nil, errValidation(fmt.Sprintf(
			"%s with key spec %s is not supported by this emulator; only RSA_2048 and ECC_NIST_P256/P384/P521 signing keys are emulated.",
			in.op, k.KeySpec))
	}
	if in.messageType == messageTypeExternalMu {
		return nil, errValidation(fmt.Sprintf(
			"MessageType EXTERNAL_MU is only valid with ML_DSA_SHAKE_256, not %s.", in.signingAlgorithm))
	}
	return sk, nil
}

// signingDigest is what the RSA primitive signs: the message hashed with the
// algorithm's hash for RAW, or the caller's digest as-is for DIGEST, which
// must be exactly as long as that hash.
func signingDigest(in signingInput, hash crypto.Hash) ([]byte, *protocol.AWSError) {
	if in.messageType == messageTypeDigest {
		if len(in.message) != hash.Size() {
			return nil, errValidation(fmt.Sprintf("Digest is invalid length for algorithm %s.", in.signingAlgorithm))
		}
		return in.message, nil
	}
	hh := hash.New()
	hh.Write(in.message)
	return hh.Sum(nil), nil
}

func (h *Handler) signTyped(ctx context.Context, req *signRequest) (*signResponse, *protocol.AWSError) {
	in := signingInput{
		op: "Sign", keyID: req.KeyId, message: req.Message,
		messageType: req.MessageType, signingAlgorithm: req.SigningAlgorithm,
	}
	if aerr := validateSigningRequest(in); aerr != nil {
		return nil, aerr
	}
	sk, aerr := h.resolveSigningKey(ctx, in)
	if aerr != nil {
		return nil, aerr
	}
	digest, aerr := signingDigest(in, sk.hash)
	if aerr != nil {
		return nil, aerr
	}
	var sig []byte
	var err error
	switch {
	case sk.ec != nil:
		// ECDSA signatures are ASN.1 DER, the form KMS returns and
		// openssl/crypto/ecdsa.VerifyASN1 accept.
		sig, err = ecdsa.SignASN1(rand.Reader, sk.ec, digest)
	case sk.pss:
		sig, err = rsa.SignPSS(rand.Reader, sk.rsa, sk.hash, digest, pssOptions(sk.hash))
	default:
		sig, err = rsa.SignPKCS1v15(rand.Reader, sk.rsa, sk.hash, digest)
	}
	if err != nil {
		return nil, protocol.ErrInternalError
	}
	return &signResponse{KeyId: sk.key.ARN, Signature: sig, SigningAlgorithm: req.SigningAlgorithm}, nil
}

func (h *Handler) verifyTyped(ctx context.Context, req *verifyRequest) (*verifyResponse, *protocol.AWSError) {
	in := signingInput{
		op: "Verify", keyID: req.KeyId, message: req.Message,
		messageType: req.MessageType, signingAlgorithm: req.SigningAlgorithm,
	}
	if aerr := validateSigningRequest(in); aerr != nil {
		return nil, aerr
	}
	if len(req.Signature) < 1 || len(req.Signature) > maxSignatureBytes {
		return nil, errValidation(fmt.Sprintf(
			"1 validation error detected: Value at 'signature' failed to satisfy constraint: "+
				"Member must have length between 1 and %d", maxSignatureBytes))
	}
	sk, aerr := h.resolveSigningKey(ctx, in)
	if aerr != nil {
		return nil, aerr
	}
	digest, aerr := signingDigest(in, sk.hash)
	if aerr != nil {
		return nil, aerr
	}
	var valid bool
	switch {
	case sk.ec != nil:
		valid = ecdsa.VerifyASN1(&sk.ec.PublicKey, digest, req.Signature)
	case sk.pss:
		valid = rsa.VerifyPSS(&sk.rsa.PublicKey, sk.hash, digest, req.Signature, pssOptions(sk.hash)) == nil
	default:
		valid = rsa.VerifyPKCS1v15(&sk.rsa.PublicKey, sk.hash, digest, req.Signature) == nil
	}
	if !valid {
		return nil, errInvalidSignature()
	}
	return &verifyResponse{KeyId: sk.key.ARN, SignatureValid: true, SigningAlgorithm: req.SigningAlgorithm}, nil
}

// pssOptions is the salt length KMS uses: equal to the digest size.
func pssOptions(h crypto.Hash) *rsa.PSSOptions {
	return &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: h}
}

// errInvalidKeyUsage is InvalidKeyUsageException (400): the key's KeyUsage is
// wrong for the operation, or the algorithm does not fit its KeySpec.
func errInvalidKeyUsage(msg string) *protocol.AWSError {
	return &protocol.AWSError{Code: "InvalidKeyUsageException", Message: msg, HTTPStatus: http.StatusBadRequest}
}

// errInvalidSignature is KMSInvalidSignatureException (400), Verify's answer
// to a signature that does not verify.
func errInvalidSignature() *protocol.AWSError {
	return &protocol.AWSError{
		Code:       "KMSInvalidSignatureException",
		Message:    "The signature verification failed.",
		HTTPStatus: http.StatusBadRequest,
	}
}
