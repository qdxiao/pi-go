package pi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// Storage keys hash structured components to avoid delimiter ambiguities and
// database text-collation differences. Adapters still verify stored identities.
func ScopeKey(scope Scope) string {
	b, _ := json.Marshal(scope)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func StorageKey(scope Scope, id string) string {
	b, _ := json.Marshal(struct {
		Scope Scope
		ID    string
	}{scope, id})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
