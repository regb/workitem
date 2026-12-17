package daemon

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/pricing/modelsdev"
)

func TestPriceSyncRetriesAndSaysSoOnce(t *testing.T) {
	catalog, err := os.ReadFile("../pricing/modelsdev/testdata/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	up, requests := false, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		if !up {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write(catalog)
	}))
	defer server.Close()
	var logged []string
	var storedAt []time.Time
	var refuse error
	p := newPriceSync(modelsdev.Source{URL: server.URL, Client: server.Client()}, func(source string, prices []model.ModelPrice, at time.Time) error {
		if source != server.URL || len(prices) == 0 {
			t.Errorf("%d prices from %s", len(prices), source)
		}
		if refuse == nil {
			storedAt = append(storedAt, at)
		}
		return refuse
	})
	p.log = func(line string) { logged = append(logged, line) }
	start := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for _, step := range []struct {
		after                    time.Duration
		up                       bool
		refuse                   error
		requests, stored, logged int
	}{
		{after: 0, requests: 1, logged: 1},
		{after: pricesRetry - time.Second, requests: 1, logged: 1},
		{after: pricesRetry, requests: 2, logged: 1},
		{after: 2 * pricesRetry, up: true, refuse: errors.New("disk full"), requests: 3, logged: 1},
		{after: 3 * pricesRetry, up: true, requests: 4, stored: 1, logged: 2},
		{after: 4 * pricesRetry, up: true, requests: 4, stored: 1, logged: 2},
		{after: 3*pricesRetry + pricesInterval, up: true, requests: 5, stored: 2, logged: 2},
		{after: 3*pricesRetry + 2*pricesInterval, requests: 6, stored: 2, logged: 3},
	} {
		up, refuse = step.up, step.refuse
		p.sync(t.Context(), func() time.Time { return start.Add(step.after) })
		if requests != step.requests || len(storedAt) != step.stored || len(logged) != step.logged {
			t.Fatalf("after %v: %d requests, %d stored, logged %q", step.after, requests, len(storedAt), logged)
		}
	}
	if !storedAt[0].Equal(start.Add(3 * pricesRetry)) {
		t.Fatalf("stored at %v", storedAt)
	}
}

func TestPriceSource(t *testing.T) {
	for value, want := range map[string]string{"": modelsdev.URL, "https://mirror.example/api.json": "https://mirror.example/api.json", "off": ""} {
		source, ok := priceSource(map[string]string{PricesVariable: value})
		if ok != (want != "") || ok && source.Name() != want {
			t.Errorf("%q: %s %v", value, source.Name(), ok)
		}
	}
	if PricesVariable != "WI_MODEL_PRICES_URL" || !strings.HasPrefix(modelsdev.URL, "https://") {
		t.Error("privateprocess.Environment turns the sync off by this name")
	}
}
