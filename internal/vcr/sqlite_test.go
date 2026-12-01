package vcr

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	corevcr "github.com/baibeicha/trectacore/vcr"
)

func TestSQLiteStoreSaveFindListClear(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "vcr.sqlite")
	store, err := OpenSQLite(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() { _ = store.Close() }()

	item := corevcr.Interaction{
		ID:          "1",
		Method:      http.MethodPost,
		URL:         "https://api.example.com/v1/charge",
		Host:        "api.example.com",
		Path:        "/v1/charge",
		Subject:     "billing",
		ReqHeaders:  http.Header{"Content-Type": []string{"application/json"}},
		ReqBody:     []byte(`{"amount":100}`),
		StatusCode:  http.StatusCreated,
		RespHeaders: http.Header{"Content-Type": []string{"application/json"}},
		RespBody:    []byte(`{"id":"ch_123"}`),
		Latency:     25 * time.Millisecond,
		RecordedAt:  time.Now().UTC(),
	}

	if err := store.Save(context.Background(), item); err != nil {
		t.Fatalf("Save: %v", err)
	}

	found, err := store.Find(context.Background(), corevcr.MatchKey{
		Method:      http.MethodPost,
		URL:         "https://api.example.com/v1/charge",
		Subject:     "billing",
		ReqBodyHash: corevcr.ComputeBodyHash(item.ReqBody),
	})
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if found.StatusCode != http.StatusCreated || string(found.RespBody) != `{"id":"ch_123"}` {
		t.Fatalf("unexpected found item: %+v", found)
	}

	list, err := store.List(context.Background(), 10)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].ID != "1" {
		t.Fatalf("unexpected list: %+v", list)
	}

	if err := store.Clear(context.Background()); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if _, err := store.Find(context.Background(), corevcr.MatchKey{Method: http.MethodPost, URL: item.URL}); !errors.Is(err, corevcr.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after Clear, got %v", err)
	}
}
