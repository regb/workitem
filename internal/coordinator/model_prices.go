package coordinator

import (
	"fmt"
	"os"
	"time"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/pricing"
	bolt "go.etcd.io/bbolt"
)

// prices is the table usage is counted at.
func (d *Database) prices() *pricing.Table { return d.priceTable.Load() }

func readModelPricesTx(tx *bolt.Tx) (model.ModelPrices, error) {
	var prices model.ModelPrices
	found, err := readProjectionTx(tx, UsageMetaProjection, usagePricesKey, &prices)
	if err != nil || found && len(prices.Prices) > 0 {
		return prices, err
	}
	snapshot := pricing.Builtin()
	return model.ModelPrices{Source: snapshot.Source, Prices: snapshot.Prices}, nil
}

// ModelPrices are the prices usage is counted at: those last synced, or
// before any sync those of the build.
func (d *Database) ModelPrices() (model.ModelPrices, error) {
	var prices model.ModelPrices
	err := d.db.View(func(tx *bolt.Tx) (err error) {
		prices, err = readModelPricesTx(tx)
		return err
	})
	return prices, err
}

// loadModelPrices makes the table of the stored prices. Ones it cannot read
// are dropped: the next sync brings them back.
func (d *Database) loadModelPrices() error {
	prices, err := d.ModelPrices()
	if err != nil {
		fmt.Fprintf(os.Stderr, "wi: drop the stored model prices: %v\n", err)
		if err := d.db.Update(func(tx *bolt.Tx) error {
			return tx.Bucket(bucketProjections).Bucket([]byte(UsageMetaProjection)).Delete([]byte(usagePricesKey))
		}); err != nil {
			return err
		}
		if prices, err = d.ModelPrices(); err != nil {
			return err
		}
	}
	d.priceTable.Store(pricing.NewTable(prices.Prices))
	return nil
}

// SyncModelPrices takes over the prices read from a source at a time. They
// price what is used from then on: usage from before keeps the price it had,
// also when it is counted again.
func (s *Server) SyncModelPrices(source string, catalog []model.ModelPrice, at time.Time) error {
	if len(catalog) == 0 {
		return apperr.Invalidf("a catalog without model prices")
	}
	for _, price := range catalog {
		if err := pricing.Validate(price); err != nil {
			return apperr.Invalidf("%s", err.Error())
		}
	}
	s.domainMu.LockFor("model prices")
	defer s.domainMu.Unlock()
	var table *pricing.Table
	if err := s.database.db.Update(func(tx *bolt.Tx) error {
		current, err := readModelPricesTx(tx)
		if err != nil {
			return err
		}
		next := model.ModelPrices{Source: source, SyncedAt: at.UTC(), Prices: pricing.Update(current.Prices, catalog, at)}
		table = pricing.NewTable(next.Prices)
		return putProjectionValue(tx, UsageMetaProjection, usagePricesKey, next)
	}); err != nil {
		return err
	}
	s.database.priceTable.Store(table)
	return nil
}

// removeFormerPricesTx deletes the prices operators set before wi read them
// from a catalog.
func removeFormerPricesTx(tx *bolt.Tx) error {
	meta := tx.Bucket(bucketProjections).Bucket([]byte(UsageMetaProjection))
	if meta == nil {
		return nil
	}
	return meta.Delete([]byte(formerPricesKey))
}
