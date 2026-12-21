package rds

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"math/big"
	"strings"
)

const (
	dbiResourceIDPrefix = "db-"
	dbiResourceIDLength = 26
	dbiResourceIDAlpha  = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
)

// newDbiResourceID mints the DbiResourceId of a new instance: "db-" and 26
// uppercase alphanumerics, the shape AWS uses. It is generated once at create
// and stored, so it is stable for the instance's life and a deleted and
// re-created identifier gets a different one, as on AWS.
func newDbiResourceID() string {
	var b strings.Builder
	b.WriteString(dbiResourceIDPrefix)
	limit := big.NewInt(int64(len(dbiResourceIDAlpha)))
	for i := 0; i < dbiResourceIDLength; i++ {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			// crypto/rand does not fail on supported platforms; fall back to a
			// fixed character rather than refuse to create an instance.
			b.WriteByte(dbiResourceIDAlpha[0])
			continue
		}
		b.WriteByte(dbiResourceIDAlpha[n.Int64()])
	}
	return b.String()
}

// dbiResourceIDFor returns the instance's DbiResourceId. A record written
// before the field existed has none stored, so one is derived from its ARN:
// stable across restarts and distinct per instance, without rewriting the
// record on a read.
func dbiResourceIDFor(inst *DBInstance) string {
	if inst.DbiResourceId != "" {
		return inst.DbiResourceId
	}
	sum := sha256.Sum256([]byte(inst.DBInstanceArn))
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:])
	return dbiResourceIDPrefix + enc[:dbiResourceIDLength]
}
