package cpa

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestFetchAPIKeys(t *testing.T) {
	expectedToken := "test-mgmt-key"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v0/management/api-keys" {
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		auth := r.Header.Get("Authorization")
		if auth != "Bearer "+expectedToken {
			t.Errorf("unexpected auth header: %s", auth)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"api-keys": []string{
				"  key-1  ",
				"",
				"key-2",
				"key-1",
				"   ",
				"key-3",
			},
		})
	}))
	defer server.Close()

	ctx := context.Background()
	keys, err := FetchAPIKeys(ctx, server.URL, expectedToken)
	if err != nil {
		t.Fatalf("FetchAPIKeys failed: %v", err)
	}

	expected := []string{"key-1", "key-2", "key-3"}
	if !reflect.DeepEqual(keys, expected) {
		t.Errorf("expected keys %v, got %v", expected, keys)
	}
}

func TestFetchModelsWithAPIKey(t *testing.T) {
	expectedToken := "client-key"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		auth := r.Header.Get("Authorization")
		if auth != "Bearer "+expectedToken {
			t.Errorf("unexpected auth header: %s", auth)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"data": []map[string]any{
				{"id": "gpt-b"},
				{"id": " gpt-a "},
				{"id": "gpt-a"},
				{"id": ""},
			},
		})
	}))
	defer server.Close()

	ctx := context.Background()
	models, err := FetchModels(ctx, server.URL, expectedToken)
	if err != nil {
		t.Fatalf("FetchModels failed: %v", err)
	}

	expected := []string{"gpt-a", "gpt-b"}
	if !reflect.DeepEqual(models, expected) {
		t.Errorf("expected models %v, got %v", expected, models)
	}
}

func TestFetchModelsAnonymous(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if auth := r.Header.Get("Authorization"); auth != "" {
			t.Errorf("expected no authorization header, got: %s", auth)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"data": []map[string]any{
				{"id": "anon-model-2"},
				{"id": "anon-model-1"},
			},
		})
	}))
	defer server.Close()

	ctx := context.Background()
	models, err := FetchModels(ctx, server.URL, "")
	if err != nil {
		t.Fatalf("FetchModels failed: %v", err)
	}

	expected := []string{"anon-model-1", "anon-model-2"}
	if !reflect.DeepEqual(models, expected) {
		t.Errorf("expected models %v, got %v", expected, models)
	}
}

func clientKeysServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v0/management/api-keys" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer mgmt" {
			t.Errorf("unexpected auth header: %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server
}

func TestFetchClientKeysValid(t *testing.T) {
	server := clientKeysServer(t, http.StatusOK, `{"api-keys":["  key-1  ","","key-2","key-1","   ","key-3"],"other":1}`)
	keys, err := FetchClientKeys(context.Background(), server.URL+"/v0/management", " mgmt ")
	if err != nil {
		t.Fatalf("FetchClientKeys failed: %v", err)
	}
	if want := []string{"key-1", "key-2", "key-3"}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
}

// TestFetchClientKeysAcceptsTrailingWhitespace covers answers ending in a
// newline, as json.Encoder and many servers write them.
func TestFetchClientKeysAcceptsTrailingWhitespace(t *testing.T) {
	for name, body := range map[string]string{
		"newline":    "{\"api-keys\":[\"a\"]}\n",
		"whitespace": "{\"api-keys\":[\"a\"]} \t\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			server := clientKeysServer(t, http.StatusOK, body)
			keys, err := FetchClientKeys(context.Background(), server.URL, "mgmt")
			if err != nil {
				t.Fatalf("FetchClientKeys failed: %v", err)
			}
			if want := []string{"a"}; !reflect.DeepEqual(keys, want) {
				t.Fatalf("keys = %v, want %v", keys, want)
			}
		})
	}
}

// TestFetchClientKeysBodySizeLimit sends a valid answer at the size limit and
// one byte over it.
func TestFetchClientKeysBodySizeLimit(t *testing.T) {
	answer := func(size int) string {
		const head, tail = `{"api-keys":["`, `"]}`
		return head + strings.Repeat("k", size-len(head)-len(tail)) + tail
	}
	server := clientKeysServer(t, http.StatusOK, answer(maxClientKeysBody))
	keys, err := FetchClientKeys(context.Background(), server.URL, "mgmt")
	if err != nil || len(keys) != 1 {
		t.Fatalf("an answer at the limit: keys = %d, err = %v", len(keys), err)
	}

	server = clientKeysServer(t, http.StatusOK, answer(maxClientKeysBody+1))
	keys, err = FetchClientKeys(context.Background(), server.URL, "mgmt")
	if err == nil || keys != nil {
		t.Fatalf("an answer over the limit: keys = %d, err = %v, want an error", len(keys), err)
	}
}

func TestFetchClientKeysExplicitEmptyList(t *testing.T) {
	server := clientKeysServer(t, http.StatusOK, `{"api-keys":[]}`)
	keys, err := FetchClientKeys(context.Background(), server.URL, "mgmt")
	if err != nil {
		t.Fatalf("FetchClientKeys failed: %v", err)
	}
	if keys == nil || len(keys) != 0 {
		t.Fatalf("keys = %#v, want an empty non-nil slice", keys)
	}
}

func TestFetchClientKeysRejectsMalformedAnswers(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
	}{
		"missing api-keys": {http.StatusOK, `{"keys":["a"]}`},
		"empty object":     {http.StatusOK, `{}`},
		"null body":        {http.StatusOK, `null`},
		"empty body":       {http.StatusOK, ``},
		"array body":       {http.StatusOK, `["a"]`},
		"null api-keys":    {http.StatusOK, `{"api-keys":null}`},
		"string api-keys":  {http.StatusOK, `{"api-keys":"a"}`},
		"null element":     {http.StatusOK, `{"api-keys":["a",null]}`},
		"number element":   {http.StatusOK, `{"api-keys":["a",1]}`},
		"object element":   {http.StatusOK, `{"api-keys":[{"key":"a"}]}`},
		"trailing json":    {http.StatusOK, `{"api-keys":["a"]}{"api-keys":["b"]}`},
		"trailing garbage": {http.StatusOK, `{"api-keys":["a"]} x`},
		"truncated":        {http.StatusOK, `{"api-keys":["a"`},
		"non-2xx":          {http.StatusInternalServerError, `{"api-keys":["a"]}`},
		"unauthorized":     {http.StatusUnauthorized, `{"error":"bad key"}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server := clientKeysServer(t, tc.status, tc.body)
			keys, err := FetchClientKeys(context.Background(), server.URL, "mgmt")
			if err == nil {
				t.Fatalf("FetchClientKeys(%s) = %v, want an error", tc.body, keys)
			}
			if keys != nil {
				t.Fatalf("keys = %v, want nil on error", keys)
			}
		})
	}
}

func TestFetchClientKeysErrorDoesNotEchoKeys(t *testing.T) {
	server := clientKeysServer(t, http.StatusOK, `{"api-keys":["sk-secret-value",42]}`)
	_, err := FetchClientKeys(context.Background(), server.URL, "mgmt")
	if err == nil {
		t.Fatal("expected an error for a number element")
	}
	if strings.Contains(err.Error(), "sk-secret-value") {
		t.Fatalf("error echoes a key: %v", err)
	}
}

func TestFetchClientKeysEmptyBaseURL(t *testing.T) {
	if _, err := FetchClientKeys(context.Background(), "  ", "mgmt"); err == nil {
		t.Fatal("expected an error for an empty base URL")
	}
}

// TestFetchClientKeysRefusesRedirects redirects the api-keys request to
// another server, which would answer a valid key list: the strict read fails
// before following it, so the target never sees the Management Key and its
// list is never used.
func TestFetchClientKeysRefusesRedirects(t *testing.T) {
	var targetHits int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"api-keys":["other-key"]}`))
	}))
	t.Cleanup(target.Close)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(origin.Close)

	keys, err := FetchClientKeys(context.Background(), origin.URL, "mgmt")
	if err == nil {
		t.Fatalf("keys = %v, want an error for a redirect", keys)
	}
	if !errors.Is(err, errAPIKeysRedirected) {
		t.Fatalf("err = %v, want the redirect refusal", err)
	}
	if targetHits != 0 {
		t.Fatalf("the redirect target was requested %d times", targetHits)
	}
	if strings.Contains(err.Error(), "mgmt") {
		t.Fatalf("error echoes the management key: %v", err)
	}

	// The lenient read keeps following redirects (model price discovery).
	lenient, err := FetchAPIKeys(context.Background(), origin.URL, "mgmt")
	if err != nil || !reflect.DeepEqual(lenient, []string{"other-key"}) {
		t.Fatalf("FetchAPIKeys = %v, %v, want the redirect followed", lenient, err)
	}
}
