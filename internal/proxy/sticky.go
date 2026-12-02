package proxy

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

const sessionHeader = "X-Proxy-Session-ID"

func requestAffinity(method, requestPath string, headers http.Header, body []byte) string {
	path, _, _ := strings.Cut(requestPath, "?")
	path = strings.TrimSuffix(path, "/")
	if method != http.MethodPost || (path != "/v1/chat/completions" && path != "/v1/responses") {
		return ""
	}
	if session := strings.TrimSpace(headers.Get(sessionHeader)); session != "" {
		return session
	}
	var payload struct {
		CacheKey string `json:"prompt_cache_key"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return ""
	}
	return strings.TrimSpace(payload.CacheKey)
}

func stickyOrder(active []*poolEntry, model, affinity string) []*poolEntry {
	type candidate struct {
		entry *poolEntry
		score uint64
	}
	seed := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(model)) + "\x00" + affinity))
	var input [sha256.Size + 8]byte
	copy(input[:], seed[:])
	ranked := make([]candidate, 0, len(active))
	for _, entry := range active {
		binary.BigEndian.PutUint64(input[sha256.Size:], uint64(entry.id))
		digest := sha256.Sum256(input[:])
		ranked = append(ranked, candidate{entry, binary.BigEndian.Uint64(digest[:])})
	}
	slices.SortFunc(ranked, func(left, right candidate) int {
		if order := cmp.Compare(right.score, left.score); order != 0 {
			return order
		}
		return cmp.Compare(left.entry.id, right.entry.id)
	})
	for index, candidate := range ranked {
		active[index] = candidate.entry
	}
	return active
}
