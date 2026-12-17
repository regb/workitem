package daemon

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/pricing/modelsdev"
)

const (
	// pricesInterval is how often the daemon reads the model prices again.
	pricesInterval = 24 * time.Hour
	// pricesRetry is when it tries again after it could not.
	pricesRetry = 15 * time.Minute
	// pricesTick is how often it looks whether either has passed, by the
	// clock: timers stand still while a computer sleeps.
	pricesTick = time.Minute
)

// PricesVariable names another URL of the models.dev catalog in the daemon's
// environment, or "off" to keep the daemon from reading it.
const PricesVariable = "WI_MODEL_PRICES_URL"

// priceSource is the catalog the environment asks for; false is none.
func priceSource(env map[string]string) (modelsdev.Source, bool) {
	value := strings.TrimSpace(env[PricesVariable])
	return modelsdev.Source{URL: value}, value != "off"
}

// priceSync keeps the daemon's model prices those of a catalog.
type priceSync struct {
	source modelsdev.Source
	store  func(source string, prices []model.ModelPrice, at time.Time) error
	log    func(string)
	// next is when to read the catalog, and failing whether the last time
	// failed, which is said once.
	next    time.Time
	failing bool
}

func newPriceSync(source modelsdev.Source, store func(string, []model.ModelPrice, time.Time) error) *priceSync {
	return &priceSync{source: source, store: store, log: func(line string) { fmt.Fprintln(os.Stderr, line) }}
}

// run syncs at once, then whenever it is due, until ctx ends.
func (p *priceSync) run(ctx context.Context) {
	ticker := time.NewTicker(pricesTick)
	defer ticker.Stop()
	for {
		p.sync(ctx, time.Now)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sync reads the catalog if it is due. When it cannot, the prices stay.
func (p *priceSync) sync(ctx context.Context, now func() time.Time) {
	// Round strips the monotonic clock.
	if now().Round(0).Before(p.next) {
		return
	}
	prices, err := p.source.Prices(ctx)
	at := now().Round(0)
	if err == nil {
		err = p.store(p.source.Name(), prices, at)
	}
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		p.next = at.Add(pricesRetry)
		if !p.failing {
			p.log(fmt.Sprintf("wi: read model prices: %v; keeping the last ones and trying again", err))
		}
		p.failing = true
		return
	}
	p.next = at.Add(pricesInterval)
	if p.failing {
		p.log("wi: model prices are read again")
	}
	p.failing = false
}
