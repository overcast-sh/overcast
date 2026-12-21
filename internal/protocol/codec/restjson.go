package codec

import (
	"net/http"

	"github.com/overcast-sh/overcast/internal/protocol"
)

// NameRESTJSON is the Smithy shape ID of the restJson1 protocol.
//
// Source: https://smithy.io/2.0/aws/protocols/aws-restjson1-protocol.html
const NameRESTJSON = "aws.protocols#restJson1"

// restJSON implements Codec for restJson1's body and error envelope. The
// operation is chosen by the HTTP method and URI, and labels, query members
// and headers are bound by the service's adapter, which hands Decode a body
// that already carries them; a codec never knows an operation's binding.
// Errors name the exception in the X-Amzn-Errortype header and answer
// {"message": ...} as application/json.
type restJSON struct{}

// RESTJSON is the singleton restJson1 codec.
var RESTJSON Codec = restJSON{}

func (restJSON) Name() string { return NameRESTJSON }

func (restJSON) Decode(r *http.Request, into any) *protocol.AWSError {
	if aerr := decodeJSONBody(r, into); aerr != nil {
		return protocol.ErrSerialization(aerr.Message)
	}
	return nil
}

func (restJSON) WriteResponse(w http.ResponseWriter, r *http.Request, status int, v any) {
	if v == nil {
		v = struct{}{}
	}
	protocol.WriteRESTJSON(w, r, status, v)
}

func (restJSON) WriteError(w http.ResponseWriter, r *http.Request, aerr *protocol.AWSError) {
	protocol.WriteRESTJSONError(w, r, aerr)
}
