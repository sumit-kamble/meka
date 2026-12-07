package protocol

import (
	"reflect"
	"testing"
)

func TestCanonicalHeaderKey(t *testing.T) {
	tests := map[string]string{
		"content-length":    "Content-Length",
		"HOST":              "Host",
		"x-forwarded-for":   "X-Forwarded-For",
		"te":                "Te",
		"already-Canonical": "Already-Canonical",
		"":                  "",
		"x--y":              "X--Y",
		"user_id":           "User_id",
	}

	for input, want := range tests {
		if got := CanonicalHeaderKey(input); got != want {
			t.Errorf("CanonicalHeaderKey(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestHeaderOperations(t *testing.T) {
	h := NewHeader()
	h.Add("content-type", "text/plain")
	h.Add("Content-Type", "text/html")

	if got := h.Get("CONTENT-TYPE"); got != "text/plain" {
		t.Fatalf("Get() = %q, want text/plain", got)
	}
	if got := h.Values("content-type"); !reflect.DeepEqual(got, []string{"text/plain", "text/html"}) {
		t.Fatalf("Values() = %#v", got)
	}

	h.Set("Content-Type", "application/json")
	if got := h.Values("content-type"); !reflect.DeepEqual(got, []string{"application/json"}) {
		t.Fatalf("Values() after Set = %#v", got)
	}

	h.Del("content-type")
	if got := h.Get("Content-Type"); got != "" {
		t.Fatalf("Get() after Del = %q, want empty", got)
	}
}

func TestHeaderToleratesNonCanonicalKeys(t *testing.T) {
	h := Header{"x-test": {"one"}}
	if got := h.Get("X-Test"); got != "one" {
		t.Fatalf("Get() = %q, want one", got)
	}
	if got := h.Values("X-Test"); !reflect.DeepEqual(got, []string{"one"}) {
		t.Fatalf("Values() = %#v", got)
	}

	h.Set("X-Test", "two")
	if got := h.Values("x-test"); !reflect.DeepEqual(got, []string{"two"}) {
		t.Fatalf("Values() after Set = %#v", got)
	}
	if _, exists := h["x-test"]; exists {
		t.Fatalf("non-canonical key was not removed")
	}
}

func TestHeaderCloneIsIndependent(t *testing.T) {
	original := Header{}
	original.Add("X-Test", "one")

	clone := original.Clone()
	clone.Set("X-Test", "two")
	clone.Add("X-Other", "value")

	if got := original.Get("X-Test"); got != "one" {
		t.Fatalf("original mutated: %q", got)
	}
	if got := original.Get("X-Other"); got != "" {
		t.Fatalf("original gained header: %q", got)
	}
}

func TestHeaderSortedNames(t *testing.T) {
	h := Header{}
	h.Set("X-B", "b")
	h.Set("X-A", "a")
	h.Set("Host", "example")

	want := []string{"Host", "X-A", "X-B"}
	if got := h.SortedNames(); !reflect.DeepEqual(got, want) {
		t.Fatalf("SortedNames() = %#v, want %#v", got, want)
	}
}

func TestValidToken(t *testing.T) {
	valid := []string{"GET", "Content-Length", "x!#$%&'*+-.^_`|~", "chunked"}
	for _, token := range valid {
		if !ValidToken(token) {
			t.Errorf("ValidToken(%q) = false, want true", token)
		}
	}

	invalid := []string{"", "Bad Header", "Bad:Header", "ümlaut", "\t", "a\x00b"}
	for _, token := range invalid {
		if ValidToken(token) {
			t.Errorf("ValidToken(%q) = true, want false", token)
		}
	}
}

func TestValidFieldValue(t *testing.T) {
	valid := []string{"", "text/plain", "a\tb", string([]byte{0x80})}
	for _, value := range valid {
		if !ValidFieldValue(value) {
			t.Errorf("ValidFieldValue(%q) = false, want true", value)
		}
	}

	invalid := []string{"a\r\nInjected: yes", "a\x00b", "a\x7fb", "a\nb"}
	for _, value := range invalid {
		if ValidFieldValue(value) {
			t.Errorf("ValidFieldValue(%q) = true, want false", value)
		}
	}
}
