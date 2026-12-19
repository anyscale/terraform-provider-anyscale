package provider

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseListPage(t *testing.T) {
	type item struct {
		ID string `json:"id"`
	}

	t.Run("decodes results and next token, ignoring extra metadata", func(t *testing.T) {
		items, next, err := parseListPage[item]("")([]byte(`{"results":[{"id":"a"},{"id":"b"}],"metadata":{"total":7,"next_paging_token":"tok"}}`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(items) != 2 || items[0].ID != "a" || items[1].ID != "b" {
			t.Fatalf("items = %+v, want a and b", items)
		}
		if next == nil || *next != "tok" {
			t.Fatalf("next = %v, want tok", next)
		}
	})

	t.Run("no next token", func(t *testing.T) {
		_, next, err := parseListPage[item]("")([]byte(`{"results":[],"metadata":{"next_paging_token":null}}`))
		if err != nil || next != nil {
			t.Fatalf("got next=%v err=%v, want nil, nil", next, err)
		}
	})

	t.Run("wrap prefixes the unmarshal error", func(t *testing.T) {
		_, _, err := parseListPage[item]("failed to parse clouds response")([]byte("not json"))
		if err == nil || !strings.HasPrefix(err.Error(), "failed to parse clouds response: ") {
			t.Fatalf("got %v, want the wrap prefix", err)
		}
	})

	t.Run("empty wrap leaves the unmarshal error unchanged", func(t *testing.T) {
		_, _, err := parseListPage[item]("")([]byte("not json"))
		var probe listPage[item]
		want := json.Unmarshal([]byte("not json"), &probe)
		if err == nil || want == nil || err.Error() != want.Error() {
			t.Fatalf("got %v, want the plain unmarshal error %v", err, want)
		}
	})
}
