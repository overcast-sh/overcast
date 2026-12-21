package s3

// PutPublicAccessBlock, GetPublicAccessBlock and DeletePublicAccessBlock store
// a bucket's public access block. Terraform's aws_s3_bucket_public_access_block
// writes it and reads it back on every refresh. The settings are held and
// returned as set; they do not yet gate ACLs or policies.

import (
	"encoding/xml"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/overcast-sh/overcast/internal/protocol"
)

type publicAccessBlockXML struct {
	XMLName               xml.Name `xml:"PublicAccessBlockConfiguration"`
	Xmlns                 string   `xml:"xmlns,attr,omitempty"`
	BlockPublicAcls       bool     `xml:"BlockPublicAcls"`
	IgnorePublicAcls      bool     `xml:"IgnorePublicAcls"`
	BlockPublicPolicy     bool     `xml:"BlockPublicPolicy"`
	RestrictPublicBuckets bool     `xml:"RestrictPublicBuckets"`
}

// PutPublicAccessBlock handles PUT /{bucket}?publicAccessBlock
// AWS docs: https://docs.aws.amazon.com/AmazonS3/latest/API/API_PutPublicAccessBlock.html
func (h *Handler) PutPublicAccessBlock(w http.ResponseWriter, r *http.Request) {
	b, aerr := h.store.getBucket(r.Context(), chi.URLParam(r, "bucket"))
	if aerr != nil {
		protocol.WriteXMLError(w, r, aerr)
		return
	}
	var cfg publicAccessBlockXML
	if err := xml.NewDecoder(r.Body).Decode(&cfg); err != nil {
		protocol.WriteXMLError(w, r, &protocol.AWSError{Code: "MalformedXML", Message: "The XML you provided was not well-formed or did not validate against our published schema", HTTPStatus: http.StatusBadRequest})
		return
	}
	b.PublicAccessBlock = &PublicAccessBlock{
		BlockPublicAcls:       cfg.BlockPublicAcls,
		IgnorePublicAcls:      cfg.IgnorePublicAcls,
		BlockPublicPolicy:     cfg.BlockPublicPolicy,
		RestrictPublicBuckets: cfg.RestrictPublicBuckets,
	}
	if aerr := h.store.putBucket(r.Context(), b); aerr != nil {
		protocol.WriteXMLError(w, r, aerr)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// GetPublicAccessBlock handles GET /{bucket}?publicAccessBlock
// AWS docs: https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetPublicAccessBlock.html
func (h *Handler) GetPublicAccessBlock(w http.ResponseWriter, r *http.Request) {
	b, aerr := h.store.getBucket(r.Context(), chi.URLParam(r, "bucket"))
	if aerr != nil {
		protocol.WriteXMLError(w, r, aerr)
		return
	}
	if b.PublicAccessBlock == nil {
		protocol.WriteXMLError(w, r, bucketConfigurationNotFound(
			"NoSuchPublicAccessBlockConfiguration", "The public access block configuration was not found"))
		return
	}
	pab := b.PublicAccessBlock
	protocol.WriteXML(w, r, http.StatusOK, publicAccessBlockXML{
		Xmlns:                 s3XMLNamespace,
		BlockPublicAcls:       pab.BlockPublicAcls,
		IgnorePublicAcls:      pab.IgnorePublicAcls,
		BlockPublicPolicy:     pab.BlockPublicPolicy,
		RestrictPublicBuckets: pab.RestrictPublicBuckets,
	})
}

// DeletePublicAccessBlock handles DELETE /{bucket}?publicAccessBlock
// AWS docs: https://docs.aws.amazon.com/AmazonS3/latest/API/API_DeletePublicAccessBlock.html
func (h *Handler) DeletePublicAccessBlock(w http.ResponseWriter, r *http.Request) {
	b, aerr := h.store.getBucket(r.Context(), chi.URLParam(r, "bucket"))
	if aerr != nil {
		protocol.WriteXMLError(w, r, aerr)
		return
	}
	b.PublicAccessBlock = nil
	if aerr := h.store.putBucket(r.Context(), b); aerr != nil {
		protocol.WriteXMLError(w, r, aerr)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
