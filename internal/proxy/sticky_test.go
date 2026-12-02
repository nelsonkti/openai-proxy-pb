package proxy

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"openai-proxy/internal/config"
)

func TestStickyAffinity(t *testing.T) {
	for _, test := range []struct{ method, path, header, body, want string }{
		{"POST", "/v1/responses?trace=yes", " local ", `{"prompt_cache_key":"shared"}`, "local"},
		{"POST", "/v1/chat/completions/", "", `{"prompt_cache_key":"shared"}`, "shared"},
		{"POST", "/v1/responses", "", `{"prompt_cache_key":42}`, ""},
		{"POST", "/v1/responses", "", `{"input":"hello"}`, ""},
		{"POST", "/v1/images/generations", "local", `{}`, ""},
		{"GET", "/v1/responses", "local", `{}`, ""},
	} {
		headers := http.Header{}
		headers.Set(sessionHeader, test.header)
		if got := requestAffinity(test.method, test.path, headers, []byte(test.body)); got != test.want {
			t.Errorf("%+v: got %q", test, got)
		}
	}
}

func TestStickyRouting(t *testing.T) {
	pool := &Pool{selection: "sticky"}
	for _, id := range []int{101, 102, 103} {
		pool.entries = append(pool.entries, &poolEntry{id: id, key: config.KeyConfig{Models: []string{"chat-*"}}})
	}
	pool.entries = append(pool.entries, &poolEntry{id: 104})
	route := func(model, session string) []int {
		t.Helper()
		entries, err := pool.orderedActiveEntriesForModel(model, session)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int
		for _, entry := range entries {
			ids = append(ids, entry.id)
		}
		return ids
	}
	const model = "chat-a"
	orders := make(map[string][]int)
	primaries := make(map[int]bool)
	modelChanges := 0
	for index := range 100 {
		session := fmt.Sprintf("session-%d", index)
		order := route(model, session)
		if len(order) != 3 || slices.Contains(order, 104) {
			t.Fatalf("model filter returned %v", order)
		}
		orders[session] = order
		primaries[order[0]] = true
		if order[0] != route("chat-b", session)[0] {
			modelChanges++
		}
	}
	if len(primaries) != 3 || modelChanges == 0 {
		t.Fatal("expected routing across keys by session and model")
	}
	slices.Reverse(pool.entries)
	for session, want := range orders {
		if got := route(model, session); !slices.Equal(got, want) {
			t.Fatalf("reordered pool changed %q: %v -> %v", session, want, got)
		}
	}
	pool.Disable(102, "test")
	for session, order := range orders {
		want := slices.DeleteFunc(order, func(id int) bool { return id == 102 })
		if got := route(model, session); !slices.Equal(got, want) {
			t.Fatalf("disable changed relative order: want %v, got %v", want, got)
		}
	}
	if route(model, "")[0] == route(model, "")[0] {
		t.Fatal("missing affinity must round-robin")
	}
}
