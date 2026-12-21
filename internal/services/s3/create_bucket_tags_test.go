package s3

import (
	"net/http"
	"strings"
	"testing"
)

// An in-process SDK call hands the handler a request whose Body is nil when it
// sends no body (internal/sdkconfig.InProcess); the sample loader's
// CreateBucket in us-east-1 is one. Reading it must not panic.
func TestCreateBucketTags_nilBodyMeansNoTags(t *testing.T) {
	// Given: no body at all

	// When: the tags are read
	tags, aerr := createBucketTags(nil)

	// Then: there are none and no error
	if aerr != nil || tags != nil {
		t.Fatalf("tags = %v, err = %v; want nil, nil", tags, aerr)
	}
}

func TestCreateBucketTags_malformedXMLIsMalformedXML(t *testing.T) {
	// Given: a body that is not XML
	body := strings.NewReader("not xml <")

	// When: the tags are read
	_, aerr := createBucketTags(body)

	// Then: the answer is MalformedXML, 400
	if aerr == nil || aerr.Code != "MalformedXML" || aerr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("err = %+v; want MalformedXML 400", aerr)
	}
}
