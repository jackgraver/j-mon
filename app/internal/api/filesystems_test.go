package api_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"j-mon/internal/client"
	"j-mon/internal/query"
)

func TestFilesystemsEndpoint(t *testing.T) {
	srv, store := newServer(t, testToken)
	seedServices(t, store)

	const good = "from=2026-11-14T00:00:00Z&to=2026-11-15T00:00:00Z&points=24"
	if code, _ := get(t, srv, "", "/v1/hosts/web-01/filesystems?"+good); code != http.StatusUnauthorized {
		t.Errorf("without a token: %d", code)
	}
	for _, q := range []string{
		"", "from=yesterday&to=2026-11-15T00:00:00Z&points=24",
		"from=2026-11-15T00:00:00Z&to=2026-11-14T00:00:00Z&points=24",
		"from=2026-11-14T00:00:00Z&to=2026-11-15T00:00:00Z&points=0",
		"from=2026-11-14T00:00:00Z&to=2026-11-15T00:00:00Z&points=1000000",
	} {
		if code, _ := get(t, srv, testToken, "/v1/hosts/web-01/filesystems?"+q); code != http.StatusBadRequest {
			t.Errorf("%q: %d, want 400", q, code)
		}
	}

	remote, err := client.New(srv.URL, testToken)
	if err != nil {
		t.Fatal(err)
	}
	f := query.FilesystemFilter{From: servicesFrom.Add(-time.Hour), To: servicesFrom, Points: 10}
	if _, err := remote.FilesystemHistory(context.Background(), "nope", f); !errors.Is(err, query.ErrNoHost) {
		t.Errorf("unknown host: %v", err)
	}
}
