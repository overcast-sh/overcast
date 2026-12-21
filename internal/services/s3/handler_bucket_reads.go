package s3

// handler_bucket_reads.go answers the bucket reads of a bucket nobody has
// configured: GetBucketAcl, GetBucketAccelerateConfiguration,
// GetBucketRequestPayment, GetBucketLogging, GetBucketReplication,
// GetObjectLockConfiguration, GetBucketOwnershipControls and
// GetPublicAccessBlock. Terraform's aws_s3_bucket calls them on every refresh
// and fails the resource on a 501 (#2356).
//
// Overcast stores none of these settings and has no Put for them, so every
// bucket answers as a new AWS bucket does. Each reads the bucket first, so a
// missing bucket is NoSuchBucket rather than the configuration's own error.

import (
	"encoding/xml"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/overcast-sh/overcast/internal/protocol"
)

const xmlSchemaInstanceNamespace = "http://www.w3.org/2001/XMLSchema-instance"

// ---- Wire format -----------------------------------------------------------

type accessControlPolicyXML struct {
	XMLName xml.Name   `xml:"AccessControlPolicy"`
	Xmlns   string     `xml:"xmlns,attr"`
	Owner   ownerXML   `xml:"Owner"`
	Grants  []grantXML `xml:"AccessControlList>Grant"`
}

type grantXML struct {
	Grantee    granteeXML `xml:"Grantee"`
	Permission string     `xml:"Permission"`
}

// granteeXML carries the xsi:type attribute SDKs read to tell a canonical user
// from a group or an e-mail grantee.
type granteeXML struct {
	XMLNSXsi    string `xml:"xmlns:xsi,attr"`
	Type        string `xml:"xsi:type,attr"`
	ID          string `xml:"ID"`
	DisplayName string `xml:"DisplayName,omitempty"`
}

type accelerateConfigurationXML struct {
	XMLName xml.Name `xml:"AccelerateConfiguration"`
	Xmlns   string   `xml:"xmlns,attr"`
}

type requestPaymentConfigurationXML struct {
	XMLName xml.Name `xml:"RequestPaymentConfiguration"`
	Xmlns   string   `xml:"xmlns,attr"`
	Payer   string   `xml:"Payer"`
}

type bucketLoggingStatusXML struct {
	XMLName xml.Name `xml:"BucketLoggingStatus"`
	Xmlns   string   `xml:"xmlns,attr"`
}

// ---- Errors ----------------------------------------------------------------

func bucketConfigurationNotFound(code, message string) *protocol.AWSError {
	return &protocol.AWSError{Code: code, Message: message, HTTPStatus: http.StatusNotFound}
}

// ---- Handlers --------------------------------------------------------------

// bucketOwner is the owner ListBuckets reports: the account.
func (h *Handler) bucketOwner() ownerXML {
	return ownerXML{ID: h.cfg.AccountID, DisplayName: "overcast"}
}

// bucketExists answers NoSuchBucket itself and reports whether the bucket
// exists.
func (h *Handler) bucketExists(w http.ResponseWriter, r *http.Request) bool {
	if _, aerr := h.store.getBucket(r.Context(), chi.URLParam(r, "bucket")); aerr != nil {
		protocol.WriteXMLError(w, r, aerr)
		return false
	}
	return true
}

// GetBucketAcl handles GET /{bucket}?acl
// AWS docs: https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetBucketAcl.html
//
// Every bucket is owned by the account and grants it FULL_CONTROL, which is
// what a new bucket has on AWS under BucketOwnerEnforced. PutBucketAcl is not
// implemented, so no other grant can exist.
func (h *Handler) GetBucketAcl(w http.ResponseWriter, r *http.Request) {
	if !h.bucketExists(w, r) {
		return
	}
	owner := h.bucketOwner()
	protocol.WriteXML(w, r, http.StatusOK, &accessControlPolicyXML{
		Xmlns: s3XMLNamespace,
		Owner: owner,
		Grants: []grantXML{{
			Grantee: granteeXML{
				XMLNSXsi:    xmlSchemaInstanceNamespace,
				Type:        "CanonicalUser",
				ID:          owner.ID,
				DisplayName: owner.DisplayName,
			},
			Permission: "FULL_CONTROL",
		}},
	})
}

// GetBucketAccelerateConfiguration handles GET /{bucket}?accelerate
// AWS docs: https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetBucketAccelerateConfiguration.html
//
// A bucket that never enabled Transfer Acceleration has no Status element.
func (h *Handler) GetBucketAccelerateConfiguration(w http.ResponseWriter, r *http.Request) {
	if !h.bucketExists(w, r) {
		return
	}
	protocol.WriteXML(w, r, http.StatusOK, &accelerateConfigurationXML{Xmlns: s3XMLNamespace})
}

// GetBucketRequestPayment handles GET /{bucket}?requestPayment
// AWS docs: https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetBucketRequestPayment.html
func (h *Handler) GetBucketRequestPayment(w http.ResponseWriter, r *http.Request) {
	if !h.bucketExists(w, r) {
		return
	}
	protocol.WriteXML(w, r, http.StatusOK, &requestPaymentConfigurationXML{Xmlns: s3XMLNamespace, Payer: "BucketOwner"})
}

// GetBucketLogging handles GET /{bucket}?logging
// AWS docs: https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetBucketLogging.html
//
// A bucket with no server access logging answers an empty BucketLoggingStatus.
func (h *Handler) GetBucketLogging(w http.ResponseWriter, r *http.Request) {
	if !h.bucketExists(w, r) {
		return
	}
	protocol.WriteXML(w, r, http.StatusOK, &bucketLoggingStatusXML{Xmlns: s3XMLNamespace})
}

// GetBucketReplication handles GET /{bucket}?replication
// AWS docs: https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetBucketReplication.html
func (h *Handler) GetBucketReplication(w http.ResponseWriter, r *http.Request) {
	if !h.bucketExists(w, r) {
		return
	}
	protocol.WriteXMLError(w, r, bucketConfigurationNotFound(
		"ReplicationConfigurationNotFoundError", "The replication configuration was not found"))
}

// GetObjectLockConfiguration handles GET /{bucket}?object-lock
// AWS docs: https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetObjectLockConfiguration.html
func (h *Handler) GetObjectLockConfiguration(w http.ResponseWriter, r *http.Request) {
	if !h.bucketExists(w, r) {
		return
	}
	protocol.WriteXMLError(w, r, bucketConfigurationNotFound(
		"ObjectLockConfigurationNotFoundError", "Object Lock configuration does not exist for this bucket"))
}

// GetBucketOwnershipControls handles GET /{bucket}?ownershipControls
// AWS docs: https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetBucketOwnershipControls.html
func (h *Handler) GetBucketOwnershipControls(w http.ResponseWriter, r *http.Request) {
	if !h.bucketExists(w, r) {
		return
	}
	protocol.WriteXMLError(w, r, bucketConfigurationNotFound(
		"OwnershipControlsNotFoundError", "The bucket ownership controls were not found"))
}

// GetPublicAccessBlock handles GET /{bucket}?publicAccessBlock
// AWS docs: https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetPublicAccessBlock.html
func (h *Handler) GetPublicAccessBlock(w http.ResponseWriter, r *http.Request) {
	if !h.bucketExists(w, r) {
		return
	}
	protocol.WriteXMLError(w, r, bucketConfigurationNotFound(
		"NoSuchPublicAccessBlockConfiguration", "The public access block configuration was not found"))
}
